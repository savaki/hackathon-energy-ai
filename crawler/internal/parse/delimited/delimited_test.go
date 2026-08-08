package delimited_test

import (
	"io"
	"runtime"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/matt/energy-crawler/internal/parse/delimited"
)

// tceqPipe is the shape TCEQ's ColdFusion endpoint returns: pipe-delimited
// ASCII, a header line, no quoting anywhere, and fields padded out with spaces.
// Note the double quote inside a company name on the Bluebonnet row — in an
// unquoted format that is a literal character, and treating it as a quote
// delimiter silently swallows the rest of the file.
const tceqPipe = "PERMIT_NUM |COMPANY                        |CITY      |ISSUED_DATE|CAPACITY_MW\n" +
	"PSD-TX-1234|Acme Power, LLC                |Odessa    |6/1/2027   |250.5\n" +
	"PSD-TX-1235|Bluebonnet \"Big Sky\" Energy Co |San Angelo|1-1-1900   |-15.5\n" +
	"PSD-TX-1236|Zero Net Repower Inc           |Amarillo  |           |0\n"

func TestPipeReader_trimsPaddingButKeepsInteriorSpaces(t *testing.T) {
	t.Parallel()
	r, err := delimited.NewPipeReader(strings.NewReader(tceqPipe))
	if err != nil {
		t.Fatalf("NewPipeReader: %v", err)
	}
	want := []string{"PERMIT_NUM", "COMPANY", "CITY", "ISSUED_DATE", "CAPACITY_MW"}
	got := r.Header()
	if len(got) != len(want) {
		t.Fatalf("Header = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("Header[%d] = %q, want %q", i, got[i], want[i])
		}
	}

	recs, err := r.ReadAll()
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	if len(recs) != 3 {
		t.Fatalf("got %d records, want 3", len(recs))
	}
	// Padding gone, interior space kept.
	if got, want := recs[0].Get("COMPANY"), "Acme Power, LLC"; got != want {
		t.Errorf("COMPANY = %q, want %q", got, want)
	}
	if got, want := recs[1].Get("CITY"), "San Angelo"; got != want {
		t.Errorf("CITY = %q, want %q — interior space must survive trimming", got, want)
	}
	// A comma inside a pipe-delimited field is just a character.
	if strings.Count(recs[0].Get("COMPANY"), ",") != 1 {
		t.Error("the comma inside COMPANY was treated as a delimiter")
	}
}

func TestPipeReader_quotesAreLiteralNotDelimiters(t *testing.T) {
	t.Parallel()
	r, _ := delimited.NewPipeReader(strings.NewReader(tceqPipe))
	recs, err := r.ReadAll()
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	got := recs[1].Get("COMPANY")
	want := `Bluebonnet "Big Sky" Energy Co`
	if got != want {
		t.Errorf("COMPANY = %q, want %q — quotes must be literal in QuoteNone mode", got, want)
	}
	// And the row after it still parses, which is what quote-swallowing breaks.
	if recs[2].Get("PERMIT_NUM") != "PSD-TX-1236" {
		t.Errorf("row after the quoted one = %q; a quote swallowed the rest of the file",
			recs[2].Get("PERMIT_NUM"))
	}
}

func TestPipeReader_typedAccessorsIncludingSentinelAndNegative(t *testing.T) {
	t.Parallel()
	r, _ := delimited.NewPipeReader(strings.NewReader(tceqPipe))
	recs, _ := r.ReadAll()

	cod, err := recs[1].Date("ISSUED_DATE")
	if err != nil {
		t.Fatalf("Date: %v", err)
	}
	if !cod.IsZero() {
		t.Errorf("ISSUED_DATE 1-1-1900 = %v, want zero time", cod)
	}
	mw, err := recs[1].Float("CAPACITY_MW")
	if err != nil {
		t.Fatalf("Float: %v", err)
	}
	if mw != -15.5 {
		t.Errorf("CAPACITY_MW = %v, want -15.5 (negative is real data)", mw)
	}
	if mw, _ := recs[2].Float("CAPACITY_MW"); mw != 0 {
		t.Errorf("zero capacity = %v, want 0", mw)
	}
	if d, err := recs[0].Date("ISSUED_DATE"); err != nil || d.Year() != 2027 {
		t.Errorf("real date = %v, %v", d, err)
	}
}

func TestReader_raggedRow_warnsAndKeepsGoing(t *testing.T) {
	t.Parallel()
	// One short row and one long row in the middle of good data. Losing the
	// other rows to either of them is the failure mode this guards.
	input := "A|B|C\n" +
		"1|2|3\n" +
		"4|5\n" + // short
		"6|7|8|9\n" + // long
		"10|11|12\n"
	r, err := delimited.NewReader(strings.NewReader(input), delimited.Config{
		Delimiter: '|', HasHeader: true, Quoting: delimited.QuoteNone,
	})
	if err != nil {
		t.Fatalf("NewReader: %v", err)
	}
	recs, err := r.ReadAll()
	if err != nil {
		t.Fatalf("ReadAll returned a fatal error for a ragged row: %v", err)
	}
	if len(recs) != 4 {
		t.Fatalf("got %d records, want 4 — a bad row must not lose the good ones", len(recs))
	}
	if recs[3].Get("A") != "10" {
		t.Errorf("last row = %v, want to still be present", recs[3].Map())
	}
	// Short row: missing column reads as empty, not an error.
	if got := recs[1].Get("C"); got != "" {
		t.Errorf("short row C = %q, want empty", got)
	}
	// Long row: extras are retained, not silently dropped.
	extra := recs[2].Extra()
	if len(extra) != 1 || extra[0] != "9" {
		t.Errorf("Extra = %v, want [9]", extra)
	}
	if got := recs[2].At(3); got != "9" {
		t.Errorf("At(3) = %q, want 9", got)
	}

	warns := r.Warnings()
	if len(warns) != 2 {
		t.Fatalf("got %d warnings, want 2: %v", len(warns), warns)
	}
	if warns[0].Kind != delimited.WarnShortRow {
		t.Errorf("warning[0].Kind = %q, want %q", warns[0].Kind, delimited.WarnShortRow)
	}
	if warns[0].Line != 3 {
		t.Errorf("warning[0].Line = %d, want 3", warns[0].Line)
	}
	if warns[0].Fields != 2 || warns[0].Expected != 3 {
		t.Errorf("warning[0] counts = %d/%d, want 2/3", warns[0].Fields, warns[0].Expected)
	}
	if warns[1].Kind != delimited.WarnLongRow || warns[1].Line != 4 {
		t.Errorf("warning[1] = %+v, want a long_row on line 4", warns[1])
	}
	if r.WarningCount() != 2 {
		t.Errorf("WarningCount = %d, want 2", r.WarningCount())
	}
	// The warning reads usefully in a log line.
	if !strings.Contains(warns[0].Error(), "line 3") {
		t.Errorf("Warning.Error() = %q, should name the line", warns[0].Error())
	}
}

func TestReader_strictFieldCount_makesRaggednessFatal(t *testing.T) {
	t.Parallel()
	input := "A|B\n1|2\n3\n"
	r, err := delimited.NewReader(strings.NewReader(input), delimited.Config{
		Delimiter: '|', HasHeader: true, Quoting: delimited.QuoteNone, StrictFieldCount: true,
	})
	if err != nil {
		t.Fatalf("NewReader: %v", err)
	}
	if _, err := r.ReadAll(); err == nil {
		t.Fatal("StrictFieldCount should turn a ragged row into an error")
	}
}

func TestReader_warningsAreCappedButCountedInFull(t *testing.T) {
	t.Parallel()
	var b strings.Builder
	b.WriteString("A|B|C\n")
	for range 50 {
		b.WriteString("1|2\n") // every row short
	}
	r, err := delimited.NewReader(strings.NewReader(b.String()), delimited.Config{
		Delimiter: '|', HasHeader: true, Quoting: delimited.QuoteNone, MaxWarnings: 5,
	})
	if err != nil {
		t.Fatalf("NewReader: %v", err)
	}
	recs, err := r.ReadAll()
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	if len(recs) != 50 {
		t.Errorf("got %d records, want 50", len(recs))
	}
	if got := len(r.Warnings()); got != 5 {
		t.Errorf("retained %d warnings, want the cap of 5", got)
	}
	if got := r.WarningCount(); got != 50 {
		t.Errorf("WarningCount = %d, want the true total of 50", got)
	}
}

func TestCSVReader_quotedFieldsWithEmbeddedDelimiters(t *testing.T) {
	t.Parallel()
	input := "docket,style,filed\n" +
		"12345,\"Application of Acme Power, LLC for a CCN\",6/1/2027\n" +
		"12346,\"Line with \"\"quotes\"\" inside\",6/2/2027\n"
	r, err := delimited.NewCSVReader(strings.NewReader(input))
	if err != nil {
		t.Fatalf("NewCSVReader: %v", err)
	}
	recs, err := r.ReadAll()
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	if len(recs) != 2 {
		t.Fatalf("got %d records, want 2", len(recs))
	}
	if got, want := recs[0].Get("style"), "Application of Acme Power, LLC for a CCN"; got != want {
		t.Errorf("style = %q, want %q", got, want)
	}
	if got, want := recs[1].Get("style"), `Line with "quotes" inside`; got != want {
		t.Errorf("style = %q, want %q", got, want)
	}
}

func TestCSVReader_multilineQuotedFieldKeepsLineNumbersHonest(t *testing.T) {
	t.Parallel()
	input := "a,b\n1,\"line one\nline two\"\n3,4\n"
	r, err := delimited.NewCSVReader(strings.NewReader(input))
	if err != nil {
		t.Fatalf("NewCSVReader: %v", err)
	}
	recs, err := r.ReadAll()
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	if len(recs) != 2 {
		t.Fatalf("got %d records, want 2", len(recs))
	}
	if recs[0].Line() != 2 {
		t.Errorf("first record line = %d, want 2", recs[0].Line())
	}
	if recs[1].Line() != 4 {
		t.Errorf("second record line = %d, want 4 (a quoted newline moved it)", recs[1].Line())
	}
}

func TestTSVReader(t *testing.T) {
	t.Parallel()
	input := "a\tb\n1\t2\n"
	r, err := delimited.NewTSVReader(strings.NewReader(input))
	if err != nil {
		t.Fatalf("NewTSVReader: %v", err)
	}
	recs, err := r.ReadAll()
	if err != nil || len(recs) != 1 || recs[0].Get("b") != "2" {
		t.Errorf("recs = %v, err = %v", recs, err)
	}
}

func TestReader_bomAndCRLFAreStripped(t *testing.T) {
	t.Parallel()
	input := "\ufeffa|b\r\n1|2\r\n"
	r, err := delimited.NewPipeReader(strings.NewReader(input))
	if err != nil {
		t.Fatalf("NewPipeReader: %v", err)
	}
	if got := r.Header(); got[0] != "a" {
		t.Errorf("Header[0] = %q, want %q — the BOM was not stripped", got[0], "a")
	}
	recs, _ := r.ReadAll()
	if len(recs) != 1 || recs[0].Get("b") != "2" {
		t.Errorf("CRLF not handled: %v", recs)
	}
}

func TestReader_blankLinesAndComments(t *testing.T) {
	t.Parallel()
	input := "# generated by ColdFusion\na|b\n\n1|2\n\n# trailing note\n3|4\n"
	r, err := delimited.NewReader(strings.NewReader(input), delimited.Config{
		Delimiter: '|', HasHeader: true, Quoting: delimited.QuoteNone, Comment: '#',
	})
	if err != nil {
		t.Fatalf("NewReader: %v", err)
	}
	recs, err := r.ReadAll()
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	if len(recs) != 2 {
		t.Fatalf("got %d records, want 2: %v", len(recs), recs)
	}
	if recs[0].Get("a") != "1" || recs[1].Get("a") != "3" {
		t.Errorf("records = %v", recs)
	}
	if r.WarningCount() != 0 {
		t.Errorf("blank lines produced %d warnings, want 0", r.WarningCount())
	}
}

func TestReader_skipLinesAndExplicitHeader(t *testing.T) {
	t.Parallel()
	input := "TCEQ EXPORT\nGENERATED 2026-08-05\n1|2\n3|4\n"
	r, err := delimited.NewReader(strings.NewReader(input), delimited.Config{
		Delimiter: '|', Quoting: delimited.QuoteNone, SkipLines: 2,
		Header: []string{"first", "second"},
	})
	if err != nil {
		t.Fatalf("NewReader: %v", err)
	}
	recs, err := r.ReadAll()
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	if len(recs) != 2 || recs[0].Get("first") != "1" || recs[1].Get("second") != "4" {
		t.Errorf("records = %v", recs)
	}
}

func TestReader_duplicateAndBlankHeaderNames(t *testing.T) {
	t.Parallel()
	input := "Status||Status\n1|2|3\n"
	r, err := delimited.NewPipeReader(strings.NewReader(input))
	if err != nil {
		t.Fatalf("NewPipeReader: %v", err)
	}
	got := r.Header()
	want := []string{"Status", "Column 2", "Status (2)"}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("Header[%d] = %q, want %q", i, got[i], want[i])
		}
	}
	recs, _ := r.ReadAll()
	if recs[0].Get("Status") != "1" || recs[0].Get("Status (2)") != "3" {
		t.Errorf("duplicate columns collapsed: %v", recs[0].Map())
	}
}

func TestReader_lookupIsCaseAndWhitespaceInsensitive(t *testing.T) {
	t.Parallel()
	r, _ := delimited.NewPipeReader(strings.NewReader(tceqPipe))
	recs, _ := r.ReadAll()
	rec := recs[0]
	for _, name := range []string{"PERMIT_NUM", "permit_num", "  PERMIT_NUM  "} {
		if got := rec.Get(name); got != "PSD-TX-1234" {
			t.Errorf("Get(%q) = %q", name, got)
		}
	}
	if rec.Get("NOPE") != "" {
		t.Error("absent column should read empty, not panic")
	}
	if rec.Has("NOPE") {
		t.Error("Has should report an absent column")
	}
	if !rec.Has("CITY") {
		t.Error("Has should report a present column")
	}
	if rec.Len() != 5 {
		t.Errorf("Len = %d, want 5", rec.Len())
	}
	if rec.At(-1) != "" || rec.At(99) != "" {
		t.Error("out-of-range At should be empty")
	}
	if rec.Extra() != nil {
		t.Error("a well-formed row should have no extras")
	}
}

func TestReader_noHeaderPositionalAccess(t *testing.T) {
	t.Parallel()
	r, err := delimited.NewReader(strings.NewReader("1|2|3\n4|5|6\n"), delimited.Config{
		Delimiter: '|', Quoting: delimited.QuoteNone,
	})
	if err != nil {
		t.Fatalf("NewReader: %v", err)
	}
	recs, err := r.ReadAll()
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	if len(recs) != 2 || recs[1].At(2) != "6" {
		t.Errorf("records = %v", recs)
	}
	if r.WarningCount() != 0 {
		t.Errorf("headerless input should not warn about arity, got %d", r.WarningCount())
	}
}

func TestReader_noTrimPreservesPadding(t *testing.T) {
	t.Parallel()
	r, err := delimited.NewReader(strings.NewReader("a|b\n  1  |2\n"), delimited.Config{
		Delimiter: '|', HasHeader: true, Quoting: delimited.QuoteNone, NoTrim: true,
	})
	if err != nil {
		t.Fatalf("NewReader: %v", err)
	}
	recs, _ := r.ReadAll()
	if got := recs[0].Get("a"); got != "  1  " {
		t.Errorf("NoTrim value = %q, want padding preserved", got)
	}
}

func TestReader_oversizeLineIsTruncatedAndWarned(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("x", 5000)
	input := "a|b\n" + long + "|2\n" + "ok|3\n"
	r, err := delimited.NewReader(strings.NewReader(input), delimited.Config{
		Delimiter: '|', HasHeader: true, Quoting: delimited.QuoteNone, MaxLineBytes: 100,
	})
	if err != nil {
		t.Fatalf("NewReader: %v", err)
	}
	recs, err := r.ReadAll()
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	var kinds []delimited.WarningKind
	for _, w := range r.Warnings() {
		kinds = append(kinds, w.Kind)
	}
	found := false
	for _, k := range kinds {
		if k == delimited.WarnOversizeLine {
			found = true
		}
	}
	if !found {
		t.Errorf("warnings = %v, want an oversize_line among them", kinds)
	}
	// The following row must still parse: truncation must not desynchronise.
	last := recs[len(recs)-1]
	if last.Get("a") != "ok" {
		t.Errorf("row after an oversize line = %q, want to still parse", last.Get("a"))
	}
}

func TestReader_malformedQuotingIsWarnedNotFatal(t *testing.T) {
	t.Parallel()
	// A bare quote mid-field in strict CSV. LazyQuotes keeps this recoverable.
	input := "a,b\n1,ok\n2,\"unterminated\n3,fine\n"
	r, err := delimited.NewCSVReader(strings.NewReader(input))
	if err != nil {
		t.Fatalf("NewCSVReader: %v", err)
	}
	if _, err := r.ReadAll(); err != nil {
		t.Fatalf("a quoting problem should not be fatal: %v", err)
	}
}

func TestNewReader_rejectsBadConfig(t *testing.T) {
	t.Parallel()
	if _, err := delimited.NewReader(nil, delimited.Config{}); err == nil {
		t.Error("nil reader should be rejected")
	}
	if _, err := delimited.NewReader(strings.NewReader("x"), delimited.Config{Delimiter: '\n'}); err == nil {
		t.Error("a newline delimiter should be rejected")
	}
	if _, err := delimited.NewReader(strings.NewReader(""), delimited.Config{HasHeader: true}); err == nil {
		t.Error("an empty input with HasHeader should be an error")
	}
}

func TestReader_emptyInput(t *testing.T) {
	t.Parallel()
	r, err := delimited.NewReader(strings.NewReader(""), delimited.Config{Delimiter: '|', Quoting: delimited.QuoteNone})
	if err != nil {
		t.Fatalf("NewReader: %v", err)
	}
	recs, err := r.ReadAll()
	if err != nil || len(recs) != 0 {
		t.Errorf("recs = %v, err = %v; want no records and no error", recs, err)
	}
}

func TestRecord_cloneAndMap(t *testing.T) {
	t.Parallel()
	r, _ := delimited.NewPipeReader(strings.NewReader(tceqPipe))
	var kept []delimited.Record
	for r.Next() {
		kept = append(kept, r.Record().Clone())
	}
	if len(kept) != 3 {
		t.Fatalf("kept %d records", len(kept))
	}
	if kept[0].Get("PERMIT_NUM") != "PSD-TX-1234" {
		t.Error("clone did not survive iteration")
	}
	m := kept[0].Map()
	if len(m) != 5 || m["CITY"] != "Odessa" {
		t.Errorf("Map = %v", m)
	}
	if kept[0].Line() != 2 {
		t.Errorf("Line = %d, want 2", kept[0].Line())
	}
	if len(kept[0].Columns()) != 5 {
		t.Errorf("Columns = %v", kept[0].Columns())
	}
}

func TestRecord_conversionErrorsNameTheCell(t *testing.T) {
	t.Parallel()
	r, _ := delimited.NewPipeReader(strings.NewReader("a|b\nnot-a-number|x\n"))
	recs, _ := r.ReadAll()
	_, err := recs[0].Float("a")
	if err == nil {
		t.Fatal("expected an error")
	}
	for _, want := range []string{"line 2", `"a"`} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q should contain %q", err, want)
		}
	}
}

func FuzzPipeSplit_neverPanics(f *testing.F) {
	f.Add(tceqPipe)
	f.Add("a|b\n1\n")
	f.Add("|||\n")
	f.Add("\x00|\xff\n")
	f.Fuzz(func(t *testing.T, s string) {
		r, err := delimited.NewReader(strings.NewReader(s), delimited.Config{
			Delimiter: '|', HasHeader: true, Quoting: delimited.QuoteNone, MaxLineBytes: 4096,
		})
		if err != nil {
			return
		}
		for r.Next() {
			rec := r.Record()
			_ = rec.Map()
			_, _ = rec.Float("a")
			_, _ = rec.Date("b")
		}
		_ = r.Err()
	})
}

func TestReader_skipLinesInQuotedCSVMode(t *testing.T) {
	t.Parallel()
	// csv.Reader wraps the same buffered reader that SkipLines consumes from,
	// so the two must not fight over buffered bytes.
	input := "PUCT FILING EXPORT\nGENERATED 2026-08-05\ndocket,style\n12345,\"Acme Power, LLC\"\n"
	r, err := delimited.NewReader(strings.NewReader(input), delimited.Config{
		Delimiter: ',', HasHeader: true, SkipLines: 2,
	})
	if err != nil {
		t.Fatalf("NewReader: %v", err)
	}
	if got := r.Header(); len(got) != 2 || got[0] != "docket" {
		t.Fatalf("Header = %v, want [docket style]", got)
	}
	recs, err := r.ReadAll()
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	if len(recs) != 1 {
		t.Fatalf("got %d records, want 1: %v", len(recs), recs)
	}
	if got, want := recs[0].Get("style"), "Acme Power, LLC"; got != want {
		t.Errorf("style = %q, want %q", got, want)
	}
}

func TestReader_lineAndRemainingTypedAccessors(t *testing.T) {
	t.Parallel()
	input := "count|active\n42|Yes\n7.5|no\n"
	r, err := delimited.NewPipeReader(strings.NewReader(input))
	if err != nil {
		t.Fatalf("NewPipeReader: %v", err)
	}
	if !r.Next() {
		t.Fatal("Next returned false on the first record")
	}
	// Reader.Line tracks the physical line of the record just returned.
	if got := r.Line(); got != 2 {
		t.Errorf("Reader.Line = %d, want 2", got)
	}
	rec := r.Record()
	if n, err := rec.Int("count"); err != nil || n != 42 {
		t.Errorf("Int = %d, %v; want 42, nil", n, err)
	}
	if b, err := rec.Bool("active"); err != nil || !b {
		t.Errorf("Bool = %v, %v; want true, nil", b, err)
	}
	if !r.Next() {
		t.Fatal("Next returned false on the second record")
	}
	if r.Line() != 3 {
		t.Errorf("Reader.Line = %d, want 3", r.Line())
	}
	rec = r.Record()
	// Int refuses to truncate; the error names the cell.
	if _, err := rec.Int("count"); err == nil {
		t.Error("Int should refuse to truncate 7.5")
	} else if !strings.Contains(err.Error(), "line 3") {
		t.Errorf("error %q should name the line", err)
	}
	if b, err := rec.Bool("active"); err != nil || b {
		t.Errorf("Bool = %v, %v; want false, nil", b, err)
	}
	if err := r.Err(); err != nil {
		t.Errorf("Err = %v, want nil", err)
	}
}

func TestWarning_sampleIsValidUTF8WhenTruncated(t *testing.T) {
	t.Parallel()
	// A long row of multi-byte characters: byte-slicing the sample would leave
	// invalid UTF-8 in the log line.
	long := strings.Repeat("é", 300)
	input := "a|b\n" + long + "|" + long + "|extra\n"
	r, err := delimited.NewPipeReader(strings.NewReader(input))
	if err != nil {
		t.Fatalf("NewPipeReader: %v", err)
	}
	if _, err := r.ReadAll(); err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	warns := r.Warnings()
	if len(warns) == 0 {
		t.Fatal("expected a long_row warning")
	}
	if !utf8.ValidString(warns[0].Sample) {
		t.Errorf("Warning.Sample is not valid UTF-8: %q", warns[0].Sample)
	}
	if !utf8.ValidString(warns[0].Error()) {
		t.Errorf("Warning.Error() is not valid UTF-8")
	}
}

func TestReader_oversizeLineDoesNotBufferTheWholeLine(t *testing.T) {
	// Regression: bufio.ReadString has no size ceiling — it grows an internal
	// buffer until it finds the delimiter, so checking MaxLineBytes afterwards
	// is too late. Feed 64 MiB with no newline against a 4 KiB cap and assert
	// peak allocation stays near the cap rather than near the input.
	const inputBytes = 64 << 20
	const cap = 4 << 10

	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)

	r, err := delimited.NewReader(
		io.LimitReader(neverEndingReader{}, inputBytes),
		delimited.Config{Delimiter: '|', Quoting: delimited.QuoteNone, MaxLineBytes: cap},
	)
	if err != nil {
		t.Fatalf("NewReader: %v", err)
	}
	n := 0
	for r.Next() {
		n++
		if got := len(r.Record().At(0)); got > cap {
			t.Fatalf("field is %d bytes, want at most the %d-byte cap", got, cap)
		}
	}
	if err := r.Err(); err != nil {
		t.Fatalf("Err: %v", err)
	}

	runtime.ReadMemStats(&after)
	allocated := after.TotalAlloc - before.TotalAlloc
	// Generous ceiling: the point is that it is proportional to the cap, not to
	// the 64 MiB of input. Buffering the line would blow straight past this.
	if allocated > 16<<20 {
		t.Errorf("allocated %d bytes reading a %d-byte unterminated line with a %d-byte cap; "+
			"the line was buffered rather than discarded", allocated, inputBytes, cap)
	}
	if r.WarningCount() == 0 {
		t.Error("expected an oversize_line warning")
	}
}

// neverEndingReader yields 'x' forever and never a newline.
type neverEndingReader struct{}

func (neverEndingReader) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = 'x'
	}
	return len(p), nil
}
