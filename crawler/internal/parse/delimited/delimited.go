// Package delimited reads the pipe-delimited, CSV and TSV text that state
// agencies export.
//
// Two behaviours drive the design.
//
// First, ragged rows are normal. A TCEQ export with 2,000 rows will contain a
// handful whose field count does not match the header, usually because an
// unescaped delimiter leaked into a free-text field. Aborting the file loses
// the 1,995 good rows, so a bad row is reported as a typed [Warning] carrying
// its line number and parsing continues. Callers decide whether to log, alert
// or ignore.
//
// Second, quoting is often absent entirely. TCEQ returns pipe-delimited ASCII
// with no quoting at all and fields padded with spaces, which means a double
// quote inside a company name is a literal character, not a quote delimiter.
// Feeding that to encoding/csv produces silent field mangling, so
// [QuoteNone] mode uses a plain splitter instead.
//
// Usage:
//
//	r, err := delimited.NewPipeReader(bytes.NewReader(body))
//	if err != nil {
//	        return err
//	}
//	for r.Next() {
//	        rec := r.Record()
//	        permit := rec.Get("PERMIT_NUM")
//	        issued, err := rec.Date("ISSUED_DATE")
//	        ...
//	}
//	if err := r.Err(); err != nil {
//	        return err // only a genuine I/O failure gets here
//	}
//	for _, w := range r.Warnings() {
//	        log.Warn("malformed row", "line", w.Line, "kind", w.Kind, "detail", w.Message)
//	}
package delimited

import (
	"bufio"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/matt/energy-crawler/internal/parse/field"
)

// Quoting selects how quote characters in the input are treated.
type Quoting int

const (
	// QuoteRFC4180 applies normal CSV quoting rules: a double quote starts a
	// quoted field in which the delimiter and newlines are literal. Correct for
	// real CSV exports.
	QuoteRFC4180 Quoting = iota
	// QuoteNone treats every byte other than the delimiter as data. Required
	// for TCEQ's pipe-delimited output, where quotes are just characters and
	// interpreting them corrupts fields.
	QuoteNone
)

// DefaultMaxWarnings bounds retained warnings so a wholly malformed file
// cannot exhaust memory. The total count is still reported in full by
// [Reader.WarningCount].
const DefaultMaxWarnings = 100

// DefaultMaxLineBytes bounds a single logical record. Government exports have
// long free-text fields, but a multi-megabyte "line" means the file is not what
// we think it is.
const DefaultMaxLineBytes = 4 << 20 // 4 MiB

// Config configures a [Reader]. The zero value is a headerless, comma-
// delimited, RFC4180-quoted reader with trimming on.
type Config struct {
	// Delimiter separates fields. Zero means ','.
	Delimiter rune
	// HasHeader reads the first non-skipped line as column names.
	HasHeader bool
	// Header supplies column names explicitly. Use it when the export has no
	// header line but the layout is documented. Ignored if HasHeader is set.
	Header []string
	// Quoting selects the field-splitting rules. See [Quoting].
	Quoting Quoting
	// NoTrim returns fields exactly as they appear, with no trimming and no
	// whitespace normalisation.
	//
	// Leave it off unless the padding is itself meaningful: TCEQ pads fields to
	// fixed widths and that padding is layout, not data. With it off, leading
	// and trailing whitespace is removed and interior whitespace runs collapse
	// to a single space.
	NoTrim bool
	// Comment, when non-zero, skips lines whose first non-space rune is this.
	Comment rune
	// KeepBlankLines emits blank lines as empty records instead of skipping
	// them.
	KeepBlankLines bool
	// SkipLines discards this many lines before anything else, for exports that
	// begin with a title block.
	SkipLines int
	// MaxWarnings caps retained warnings. Zero means [DefaultMaxWarnings];
	// negative means unlimited.
	MaxWarnings int
	// MaxLineBytes caps one logical record, bounding peak memory on a corrupt
	// file that contains no line breaks. Zero means [DefaultMaxLineBytes].
	// Exceeding it truncates the record and raises a [WarnOversizeLine].
	//
	// It applies to [QuoteNone] only. In [QuoteRFC4180] mode encoding/csv does
	// the buffering and imposes no ceiling of its own, so a single unterminated
	// quoted field can be read in full. For untrusted CSV, wrap the input in an
	// io.LimitReader as well.
	MaxLineBytes int
	// StrictFieldCount turns a ragged row into a hard error instead of a
	// warning. Off by default, and turning it on is almost always wrong for
	// these sources.
	StrictFieldCount bool
}

// WarningKind categorises a [Warning] so callers can alert on the ones that
// matter without matching on message text.
type WarningKind string

// Warning kinds.
const (
	// WarnShortRow means the row had fewer fields than the header. Missing
	// fields read as "".
	WarnShortRow WarningKind = "short_row"
	// WarnLongRow means the row had more fields than the header. The extras are
	// kept and reachable through [Record.At] and [Record.Extra].
	WarnLongRow WarningKind = "long_row"
	// WarnMalformed means the line could not be split at all — a quoting error
	// in RFC4180 mode. The row is skipped.
	WarnMalformed WarningKind = "malformed"
	// WarnOversizeLine means a logical record exceeded MaxLineBytes and was
	// truncated. Data loss: alert on this one.
	WarnOversizeLine WarningKind = "oversize_line"
)

// Warning reports one row that did not match expectations, without stopping the
// file. It implements error so it can be returned or wrapped where a caller
// wants to escalate a specific kind.
type Warning struct {
	// Line is the 1-based physical line number in the input.
	Line int
	// Kind categorises the problem.
	Kind WarningKind
	// Fields is how many fields the row actually had.
	Fields int
	// Expected is how many the header defines. Zero when there is no header.
	Expected int
	// Message is a human-readable explanation.
	Message string
	// Sample is a truncated copy of the offending line, for the log.
	Sample string
}

// Error implements the error interface.
func (w Warning) Error() string {
	return fmt.Sprintf("delimited: line %d: %s (%d fields, expected %d): %s",
		w.Line, w.Kind, w.Fields, w.Expected, w.Message)
}

// Reader streams records from delimited text. It is not safe for concurrent
// use.
type Reader struct {
	cfg      Config
	br       *bufio.Reader
	csv      *csv.Reader
	header   []string
	index    map[string]int
	line     int
	cur      Record
	warnings []Warning
	warnMax  int
	warnAll  int
	err      error
	done     bool
}

// NewReader returns a reader over r using cfg.
func NewReader(r io.Reader, cfg Config) (*Reader, error) {
	if r == nil {
		return nil, errors.New("delimited: NewReader: nil reader")
	}
	if cfg.Delimiter == 0 {
		cfg.Delimiter = ','
	}
	if cfg.Delimiter == '\n' || cfg.Delimiter == '\r' {
		return nil, fmt.Errorf("delimited: invalid delimiter %q", cfg.Delimiter)
	}
	if cfg.MaxLineBytes <= 0 {
		cfg.MaxLineBytes = DefaultMaxLineBytes
	}
	warnMax := cfg.MaxWarnings
	if warnMax == 0 {
		warnMax = DefaultMaxWarnings
	}

	rd := &Reader{cfg: cfg, br: bufio.NewReaderSize(r, 64<<10), warnMax: warnMax}
	rd.stripBOM()

	if cfg.Quoting == QuoteRFC4180 {
		cr := csv.NewReader(rd.br)
		cr.Comma = cfg.Delimiter
		// Never let encoding/csv enforce the field count: raggedness is handled
		// here as a warning, not as a fatal error.
		cr.FieldsPerRecord = -1
		// Real exports contain stray quotes inside unquoted fields; lazy
		// quoting keeps them as data instead of failing the file.
		cr.LazyQuotes = true
		cr.ReuseRecord = true
		if cfg.Comment != 0 {
			cr.Comment = cfg.Comment
		}
		rd.csv = cr
	}

	for range cfg.SkipLines {
		if _, err := rd.readRaw(); err != nil && !errors.Is(err, io.EOF) {
			return nil, err
		}
	}
	if cfg.HasHeader {
		if err := rd.readHeader(); err != nil {
			return nil, err
		}
	} else if len(cfg.Header) > 0 {
		rd.setHeader(cfg.Header)
	}
	return rd, nil
}

// NewCSVReader returns a comma-delimited reader with a header row.
func NewCSVReader(r io.Reader) (*Reader, error) {
	return NewReader(r, Config{Delimiter: ',', HasHeader: true})
}

// NewTSVReader returns a tab-delimited reader with a header row. Tabs are not
// quoted in practice, so quoting is disabled.
func NewTSVReader(r io.Reader) (*Reader, error) {
	return NewReader(r, Config{Delimiter: '\t', HasHeader: true, Quoting: QuoteNone})
}

// NewPipeReader returns a reader for TCEQ-style output: pipe-delimited, a
// header line, no quoting, padded fields trimmed.
func NewPipeReader(r io.Reader) (*Reader, error) {
	return NewReader(r, Config{Delimiter: '|', HasHeader: true, Quoting: QuoteNone})
}

func (rd *Reader) stripBOM() {
	b, err := rd.br.Peek(3)
	if err == nil && len(b) == 3 && b[0] == 0xEF && b[1] == 0xBB && b[2] == 0xBF {
		_, _ = rd.br.Discard(3)
	}
}

func (rd *Reader) setHeader(names []string) {
	rd.header = make([]string, len(names))
	rd.index = make(map[string]int, len(names)*2)
	seen := map[string]int{}
	for i, n := range names {
		name := field.Norm(n)
		if name == "" {
			name = fmt.Sprintf("Column %d", i+1)
		}
		key := field.Key(name)
		if c := seen[key]; c > 0 {
			seen[key] = c + 1
			name = fmt.Sprintf("%s (%d)", name, c+1)
			key = field.Key(name)
		} else {
			seen[key] = 1
		}
		rd.header[i] = name
		if _, dup := rd.index[name]; !dup {
			rd.index[name] = i
		}
		if k := field.Key(name); k != name {
			if _, dup := rd.index[k]; !dup {
				rd.index[k] = i
			}
		}
	}
}

func (rd *Reader) readHeader() error {
	for {
		fields, ok, err := rd.readFields()
		if err != nil {
			return err
		}
		if !ok {
			return errors.New("delimited: input has no header line")
		}
		if len(fields) == 0 || (len(fields) == 1 && field.Empty(fields[0])) {
			continue // skip leading blank lines before the header
		}
		rd.setHeader(fields)
		return nil
	}
}

// Header returns the column names, resolved the same way [xlsx] resolves them:
// normalised, never empty, duplicates suffixed.
func (rd *Reader) Header() []string {
	out := make([]string, len(rd.header))
	copy(out, rd.header)
	return out
}

// Line returns the 1-based physical line number of the current record.
func (rd *Reader) Line() int { return rd.line }

// Next advances to the next record, returning false at end of input or on a
// fatal error. Rows that produce a [Warning] are still returned unless they
// could not be split at all.
func (rd *Reader) Next() bool {
	if rd.done || rd.err != nil {
		return false
	}
	for {
		fields, ok, err := rd.readFields()
		if err != nil {
			rd.err = err
			return false
		}
		if !ok {
			rd.done = true
			return false
		}
		if fields == nil {
			continue // skipped blank or comment line
		}
		rd.checkArity(fields)
		if rd.err != nil {
			return false
		}
		rd.cur = Record{header: rd.header, index: rd.index, fields: fields, line: rd.line}
		return true
	}
}

// checkArity records a warning when the field count does not match the header.
func (rd *Reader) checkArity(fields []string) {
	if len(rd.header) == 0 {
		return
	}
	switch {
	case len(fields) < len(rd.header):
		rd.warn(Warning{
			Kind: WarnShortRow, Fields: len(fields), Expected: len(rd.header),
			Message: "row has fewer fields than the header; missing columns read as empty",
			Sample:  sample(fields),
		})
	case len(fields) > len(rd.header):
		rd.warn(Warning{
			Kind: WarnLongRow, Fields: len(fields), Expected: len(rd.header),
			Message: "row has more fields than the header; extras are available via Record.Extra",
			Sample:  sample(fields),
		})
	}
}

// sample renders a truncated copy of a row for the log. Truncation is by rune,
// not byte: these files carry UTF-8 company names and slicing mid-rune would put
// invalid UTF-8 into a log line or an error string.
func sample(fields []string) string {
	const maxRunes = 120
	s := strings.Join(fields, "|")
	if r := []rune(s); len(r) > maxRunes {
		s = string(r[:maxRunes]) + "…"
	}
	return s
}

func (rd *Reader) warn(w Warning) {
	w.Line = rd.line
	rd.warnAll++
	if rd.cfg.StrictFieldCount && (w.Kind == WarnShortRow || w.Kind == WarnLongRow) {
		rd.err = w
		return
	}
	if rd.warnMax < 0 || len(rd.warnings) < rd.warnMax {
		rd.warnings = append(rd.warnings, w)
	}
}

// readFields returns the next row's fields. ok is false at end of input; a nil
// slice with ok true means the line was skipped (blank or comment).
func (rd *Reader) readFields() (fields []string, ok bool, err error) {
	if rd.csv != nil {
		rec, err := rd.csv.Read()
		if errors.Is(err, io.EOF) {
			return nil, false, nil
		}
		if err != nil {
			var pe *csv.ParseError
			if errors.As(err, &pe) {
				rd.line = pe.Line
				rd.warn(Warning{Kind: WarnMalformed, Message: pe.Err.Error()})
				return nil, true, nil // skipped; the rest of the file still parses
			}
			return nil, false, fmt.Errorf("delimited: read: %w", err)
		}
		// FieldPos gives the true line even when a quoted field spanned several
		// physical lines, which a naive counter would get wrong.
		if len(rec) > 0 {
			rd.line, _ = rd.csv.FieldPos(0)
		} else {
			rd.line++
		}
		// csv.Reader with ReuseRecord hands back a slice it will overwrite.
		out := make([]string, len(rec))
		for i, f := range rec {
			out[i] = rd.trim(f)
		}
		if !rd.cfg.KeepBlankLines && isBlank(out) {
			return nil, true, nil
		}
		return out, true, nil
	}

	line, err := rd.readRaw()
	if errors.Is(err, io.EOF) && line == "" {
		return nil, false, nil
	}
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, false, err
	}
	if rd.cfg.Comment != 0 {
		if t := strings.TrimLeft(line, " \t"); t != "" && rune(t[0]) == rd.cfg.Comment {
			return nil, true, nil
		}
	}
	if !rd.cfg.KeepBlankLines && strings.TrimSpace(line) == "" {
		return nil, true, nil
	}
	return rd.split(line), true, nil
}

// readRaw reads one physical line, stripping the newline and any CR, and
// enforcing MaxLineBytes.
//
// It reads through bufio.Reader.ReadSlice rather than ReadString because
// ReadString has no size ceiling: when the delimiter is far away it grows an
// internal buffer to hold the whole line and only then returns, so a truncation
// check afterwards is too late to prevent the allocation. ReadSlice returns at
// most one buffer's worth and reports ErrBufferFull, which lets the excess be
// discarded as it arrives. Peak memory is therefore MaxLineBytes plus one
// buffer, not the length of whatever the source sent.
func (rd *Reader) readRaw() (string, error) {
	var sb strings.Builder
	truncated := false
	var readErr error
	for {
		frag, err := rd.br.ReadSlice('\n')
		if remaining := rd.cfg.MaxLineBytes - sb.Len(); len(frag) > remaining {
			if remaining > 0 {
				// strings.Builder copies, so it is safe to keep this slice of
				// the reader's buffer.
				sb.Write(frag[:remaining])
			}
			truncated = true
		} else {
			sb.Write(frag)
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue // the newline is further along; keep draining
		}
		if err != nil {
			readErr = err
		}
		break
	}
	s := trimEOL(sb.String())
	// Do not count a zero-length read at EOF as a line.
	if readErr == nil || s != "" {
		rd.line++
	}
	if truncated {
		rd.warn(Warning{Kind: WarnOversizeLine, Message: "line exceeded MaxLineBytes and was truncated"})
	}
	return s, readErr
}

func trimEOL(s string) string {
	s = strings.TrimSuffix(s, "\n")
	return strings.TrimSuffix(s, "\r")
}

func (rd *Reader) trim(s string) string {
	if rd.cfg.NoTrim {
		return s
	}
	// Trim the fixed-width padding and normalise the non-breaking spaces these
	// exports pick up. Interior single spaces — "Mitsubishi Electric Power
	// Products" — survive; runs of whitespace collapse to one, matching the xlsx
	// package so the two feel the same. Set Config.NoTrim for byte-exact fields.
	return strings.Trim(field.Norm(s), " ")
}

// split divides an unquoted line on the delimiter. Every other byte, including
// double quotes, is data.
func (rd *Reader) split(line string) []string {
	parts := strings.Split(line, string(rd.cfg.Delimiter))
	for i := range parts {
		parts[i] = rd.trim(parts[i])
	}
	return parts
}

func isBlank(fields []string) bool {
	for _, f := range fields {
		if strings.TrimSpace(f) != "" {
			return false
		}
	}
	return true
}

// Record returns the current record. It is valid until the next call to Next.
func (rd *Reader) Record() Record { return rd.cur }

// Err returns the first fatal error. A ragged row is not fatal and appears in
// [Reader.Warnings] instead; only I/O failures and, when
// Config.StrictFieldCount is set, arity mismatches land here.
func (rd *Reader) Err() error { return rd.err }

// Warnings returns the retained warnings, capped at Config.MaxWarnings.
func (rd *Reader) Warnings() []Warning {
	out := make([]Warning, len(rd.warnings))
	copy(out, rd.warnings)
	return out
}

// WarningCount returns the total number of warnings raised, including those
// dropped by the cap. Report this number, not len(Warnings()), when claiming
// how clean a file was.
func (rd *Reader) WarningCount() int { return rd.warnAll }

// ReadAll drains the reader into a slice. It defeats the streaming design and
// exists for tests and for small files whose size is known; do not use it on a
// multi-hundred-megabyte export.
func (rd *Reader) ReadAll() ([]Record, error) {
	var out []Record
	for rd.Next() {
		out = append(out, rd.Record().Clone())
	}
	return out, rd.Err()
}

// Record is one row, addressable by column name or position. Reading an absent
// column returns the zero value rather than panicking.
type Record struct {
	header []string
	index  map[string]int
	fields []string
	line   int
}

// Line returns the 1-based input line this record came from.
func (r Record) Line() int { return r.line }

// Columns returns the column names.
func (r Record) Columns() []string { return r.header }

// Len returns how many fields the row actually had, which may differ from the
// header width on a ragged row.
func (r Record) Len() int { return len(r.fields) }

// Has reports whether the named column exists in the header.
func (r Record) Has(col string) bool {
	_, ok := r.lookup(col)
	return ok
}

func (r Record) lookup(col string) (int, bool) {
	if i, ok := r.index[col]; ok {
		return i, true
	}
	i, ok := r.index[field.Key(col)]
	return i, ok
}

// Get returns a column's value, or "" if the column is absent or the row is
// short.
func (r Record) Get(col string) string {
	i, ok := r.lookup(col)
	if !ok || i >= len(r.fields) {
		return ""
	}
	return r.fields[i]
}

// At returns the value at a zero-based position, including positions past the
// header width on a long row.
func (r Record) At(i int) string {
	if i < 0 || i >= len(r.fields) {
		return ""
	}
	return r.fields[i]
}

// Extra returns the fields beyond the header width. Empty for a well-formed
// row. Keeping them rather than discarding them is what makes a long row
// recoverable after the fact.
func (r Record) Extra() []string {
	if len(r.fields) <= len(r.header) {
		return nil
	}
	out := make([]string, len(r.fields)-len(r.header))
	copy(out, r.fields[len(r.header):])
	return out
}

// Map returns the record keyed by column name. The returned map is a copy and
// is safe to retain.
func (r Record) Map() map[string]string {
	m := make(map[string]string, len(r.header))
	for i, name := range r.header {
		if i < len(r.fields) {
			m[name] = r.fields[i]
		} else {
			m[name] = ""
		}
	}
	return m
}

// Clone returns a deep copy that stays valid after the reader advances.
func (r Record) Clone() Record {
	f := make([]string, len(r.fields))
	copy(f, r.fields)
	r.fields = f
	return r
}

// Date parses a column as a date. A missing date, including the "1-1-1900"
// sentinel, returns the zero time with a nil error.
func (r Record) Date(col string) (time.Time, error) {
	t, err := field.Date(r.Get(col))
	if err != nil {
		return time.Time{}, r.wrap(col, err)
	}
	return t, nil
}

// Float parses a column as a float64. Zero and negative results are valid data.
func (r Record) Float(col string) (float64, error) {
	f, err := field.Float(r.Get(col))
	if err != nil {
		return 0, r.wrap(col, err)
	}
	return f, nil
}

// Int parses a column as an int64.
func (r Record) Int(col string) (int64, error) {
	i, err := field.Int(r.Get(col))
	if err != nil {
		return 0, r.wrap(col, err)
	}
	return i, nil
}

// Bool parses a column as a bool.
func (r Record) Bool(col string) (bool, error) {
	b, err := field.Bool(r.Get(col))
	if err != nil {
		return false, r.wrap(col, err)
	}
	return b, nil
}

func (r Record) wrap(col string, err error) error {
	return fmt.Errorf("delimited: line %d column %q: %w", r.line, col, err)
}
