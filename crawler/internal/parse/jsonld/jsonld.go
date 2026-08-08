// Package jsonld extracts and decodes application/ld+json blocks embedded in
// HTML pages.
//
// Conference and event sites publish their agendas as schema.org Person and
// Event objects in <script type="application/ld+json"> tags, which is far more
// reliable than scraping their rendered markup. One site in scope emits 46
// separate blocks on a single page, so "find the JSON-LD block" is the wrong
// mental model — [ExtractBlocks] returns all of them and [FilterType] narrows.
//
// Real-world sloppiness this tolerates rather than rejects, all of it verified
// against live pages:
//
//   - A page carries many blocks, and one of them being malformed must not lose
//     the other 45. Per-block failures are collected as [BlockError].
//   - Objects hide inside an "@graph" wrapper, or the block's top level is an
//     array rather than an object. Both are flattened.
//   - Enum-valued fields arrive as the empty string ("eventAttendanceMode": "").
//     Decoding into a map keeps that harmless, and [Object.String] reports it as
//     absent rather than as a bogus value.
//   - "sameAs" entries carry leading and trailing whitespace, sometimes a
//     newline, inside the URL string. [Object.Strings] trims them and drops the
//     empties instead of emitting a URL that fails to resolve.
//   - Fields that are documented as arrays arrive as a bare string, and vice
//     versa. The accessors take both.
//
// Usage:
//
//	objs, err := jsonld.Extract(bytes.NewReader(resp.Body))
//	if err != nil {
//	        return err
//	}
//	for _, o := range jsonld.FilterType(objs, "Person") {
//	        name := o.String("name")
//	        profiles := o.SameAs() // trimmed, empties dropped
//	        var p jsonld.Person
//	        if err := o.Decode(&p); err != nil {
//	                log.Warn("bad Person block", "err", err)
//	                continue
//	        }
//	        ...
//	}
package jsonld

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"

	"github.com/matt/energy-crawler/internal/parse/field"
)

// Limits applied to untrusted pages. The per-block cap alone is not enough:
// a page can stay under it and still exhaust memory through sheer count, and
// html.Parse builds the whole DOM before any per-block limit can apply.
const (
	// MaxBlockBytes bounds one script block. A page that declares a hundred
	// megabytes of JSON-LD is not a conference agenda.
	MaxBlockBytes = 8 << 20 // 8 MiB
	// MaxBlocks bounds how many blocks are extracted from one page. The real
	// worst case in scope is 46; anything past this is not an agenda.
	MaxBlocks = 4096
	// MaxObjects bounds how many objects one page yields once "@graph" wrappers
	// and arrays are flattened.
	MaxObjects = 100_000
	// MaxDocumentBytes bounds the HTML read before parsing. A DOM costs many
	// times its source bytes, so this is the limit that actually protects a
	// memory-limited Lambda.
	MaxDocumentBytes = 16 << 20 // 16 MiB
)

// MimeType is the script type these blocks are declared with. Matching is on
// this prefix, case-insensitively, so `type="application/ld+json; charset=utf-8"`
// is still recognised.
const MimeType = "application/ld+json"

// Object is one decoded JSON-LD object. It is a plain map so that a field the
// publisher got wrong — an empty-string enum, a number where a string was
// promised — cannot fail the decode of the whole block. Use the accessors, or
// [Object.Decode] into a struct once the block is known to be well-formed.
type Object map[string]any

// Block is one <script type="application/ld+json"> element on the page.
type Block struct {
	// Index is the block's position in document order, from 0.
	Index int
	// Raw is the block's exact bytes, retained so a decode failure can be
	// reported with the text that caused it.
	Raw []byte
	// Objects are the objects the block yielded after flattening any "@graph"
	// wrapper and any top-level array. A well-formed block with one object
	// yields one; a "@graph" of 46 yields 46.
	Objects []Object
	// Err is non-nil when the block could not be decoded. The other blocks on
	// the page are unaffected.
	Err error
}

// BlockError reports a block that failed to decode, naming its position so the
// offending <script> can be found in the page source.
type BlockError struct {
	// Index is the block's document-order position.
	Index int
	// Sample is the start of the block's text, truncated.
	Sample string
	// Err is the underlying decode error.
	Err error
}

// Error implements the error interface.
func (e *BlockError) Error() string {
	return fmt.Sprintf("jsonld: block %d: %v (starts %q)", e.Index, e.Err, e.Sample)
}

// Unwrap returns the underlying decode error.
func (e *BlockError) Unwrap() error { return e.Err }

// ErrNoBlocks is returned by [ExtractOne] when a page contains no JSON-LD.
var ErrNoBlocks = errors.New("jsonld: no application/ld+json blocks found")

// ExtractBlocks returns every JSON-LD block on the page, in document order,
// including blocks that failed to decode (with Block.Err set). Input is
// truncated at [MaxDocumentBytes] and at most [MaxBlocks] blocks are returned.
//
// A returned error means the HTML itself could not be read, never that a block
// was malformed — losing 45 good blocks to one bad one is the failure this
// package exists to avoid.
func ExtractBlocks(r io.Reader) ([]Block, error) {
	doc, err := html.Parse(io.LimitReader(r, MaxDocumentBytes))
	if err != nil {
		return nil, fmt.Errorf("jsonld: parse html: %w", err)
	}
	return ExtractBlocksFromNode(doc), nil
}

// ExtractBlocksFromNode is [ExtractBlocks] over an already-parsed document.
func ExtractBlocksFromNode(root *html.Node) []Block {
	var blocks []Block
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if len(blocks) >= MaxBlocks {
			return
		}
		if n.Type == html.ElementNode && n.DataAtom == atom.Script && isLDJSON(n) {
			b := Block{Index: len(blocks), Raw: []byte(scriptText(n))}
			b.Objects, b.Err = decodeBlock(b.Raw)
			if b.Err != nil {
				b.Err = &BlockError{Index: b.Index, Sample: sample(b.Raw), Err: b.Err}
			}
			blocks = append(blocks, b)
			return
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(root)
	return blocks
}

// Extract returns every object from every block on the page, flattened.
//
// It is the common entry point. Blocks that failed to decode are skipped; call
// [ExtractBlocks] instead when the failures themselves need reporting.
func Extract(r io.Reader) ([]Object, error) {
	blocks, err := ExtractBlocks(r)
	if err != nil {
		return nil, err
	}
	var out []Object
	for _, b := range blocks {
		if len(out)+len(b.Objects) > MaxObjects {
			out = append(out, b.Objects[:MaxObjects-len(out)]...)
			break
		}
		out = append(out, b.Objects...)
	}
	return out, nil
}

// ExtractString is [Extract] over a string.
func ExtractString(s string) ([]Object, error) { return Extract(strings.NewReader(s)) }

// ExtractOne returns the first object of the given @type on the page.
//
// It returns [ErrNoBlocks] only when the page carries no JSON-LD at all. A page
// whose blocks all failed to decode returns the joined [BlockError]s instead —
// "there is none" and "there was some and it was broken" are different facts,
// and the second one is a publisher regression worth alerting on.
func ExtractOne(r io.Reader, typ string) (Object, bool, error) {
	blocks, err := ExtractBlocks(r)
	if err != nil {
		return nil, false, err
	}
	if len(blocks) == 0 {
		return nil, false, ErrNoBlocks
	}
	found := 0
	for _, b := range blocks {
		found += len(b.Objects)
		for _, o := range b.Objects {
			if o.HasType(typ) {
				return o, true, nil
			}
		}
	}
	if found == 0 {
		if errs := Errors(blocks); len(errs) > 0 {
			return nil, false, fmt.Errorf("jsonld: all %d blocks failed to decode: %w",
				len(blocks), errors.Join(errs...))
		}
	}
	return nil, false, nil
}

// Errors returns the decode failures across a set of blocks. Log these: a
// publisher that starts emitting broken JSON-LD is a signal worth seeing before
// the record count quietly drops.
func Errors(blocks []Block) []error {
	var out []error
	for _, b := range blocks {
		if b.Err != nil {
			out = append(out, b.Err)
		}
	}
	return out
}

func isLDJSON(n *html.Node) bool {
	for _, a := range n.Attr {
		if strings.EqualFold(a.Key, "type") {
			t := strings.ToLower(strings.TrimSpace(a.Val))
			// Tolerate a charset parameter and stray whitespace.
			t, _, _ = strings.Cut(t, ";")
			return strings.TrimSpace(t) == MimeType
		}
	}
	return false
}

// scriptText returns a script element's raw text. The HTML parser does not
// decode entities inside <script>, so this is the literal JSON source.
func scriptText(n *html.Node) string {
	var sb strings.Builder
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if c.Type == html.TextNode {
			if sb.Len()+len(c.Data) > MaxBlockBytes {
				sb.WriteString(c.Data[:max(0, MaxBlockBytes-sb.Len())])
				break
			}
			sb.WriteString(c.Data)
		}
	}
	return sb.String()
}

// sample renders the start of a block for an error message. Truncation is by
// rune, not byte, so a multi-byte character at the cut point cannot leave
// invalid UTF-8 in the error string.
func sample(b []byte) string {
	const maxRunes = 80
	s := strings.TrimSpace(string(b))
	if r := []rune(s); len(r) > maxRunes {
		s = string(r[:maxRunes]) + "…"
	}
	return s
}

// decodeBlock turns one script body into objects, flattening a top-level array
// and any "@graph" wrapper.
func decodeBlock(raw []byte) ([]Object, error) {
	s := cleanScriptBody(string(raw))
	if s == "" {
		return nil, errors.New("empty block")
	}
	var v any
	if err := json.Unmarshal([]byte(s), &v); err != nil {
		return nil, err
	}
	return flatten(v, 0), nil
}

// cleanScriptBody strips the wrappers publishers put around inline JSON: a BOM,
// CDATA markers left over from XHTML templates, and HTML comment fences.
func cleanScriptBody(s string) string {
	s = strings.TrimSpace(s)
	s = strings.TrimPrefix(s, "\ufeff")
	s = strings.TrimSpace(s)
	for _, pair := range [][2]string{
		{"<!--", "-->"},
		{"//<![CDATA[", "//]]>"},
		{"<![CDATA[", "]]>"},
		{"/*<![CDATA[*/", "/*]]>*/"},
	} {
		if strings.HasPrefix(s, pair[0]) {
			s = strings.TrimPrefix(s, pair[0])
			s = strings.TrimSuffix(strings.TrimSpace(s), pair[1])
			s = strings.TrimSpace(s)
		}
	}
	return s
}

// maxGraphDepth bounds "@graph" nesting so a self-referential or hostile
// document cannot drive unbounded recursion.
const maxGraphDepth = 16

// flatten expands arrays and "@graph" wrappers into a flat list of objects.
func flatten(v any, depth int) []Object {
	if depth > maxGraphDepth {
		return nil
	}
	switch t := v.(type) {
	case []any:
		var out []Object
		for _, e := range t {
			out = append(out, flatten(e, depth+1)...)
		}
		return out
	case map[string]any:
		if g, ok := t["@graph"]; ok {
			inner := flatten(g, depth+1)
			if len(inner) > 0 {
				// A bare {"@context":…, "@graph":[…]} is a container, not a
				// record, so only its members are returned. A wrapper that also
				// declares its own "@type" is a real object AND a container —
				// some publishers hang the graph off the WebPage node — so it is
				// returned alongside its members rather than discarded.
				if _, typed := t["@type"]; typed {
					return append([]Object{Object(t)}, inner...)
				}
				return inner
			}
		}
		return []Object{Object(t)}
	default:
		return nil
	}
}

// FilterType returns the objects whose @type includes typ. Matching ignores
// case and any schema.org URL prefix, so "Person", "person" and
// "https://schema.org/Person" all match.
func FilterType(objs []Object, typ string) []Object {
	var out []Object
	for _, o := range objs {
		if o.HasType(typ) {
			out = append(out, o)
		}
	}
	return out
}

// Types returns the distinct @type values present, in first-seen order. Useful
// when adding a source: dump it once to see what the page actually publishes.
func Types(objs []Object) []string {
	var out []string
	seen := map[string]struct{}{}
	for _, o := range objs {
		for _, t := range o.Type() {
			if _, dup := seen[t]; dup {
				continue
			}
			seen[t] = struct{}{}
			out = append(out, t)
		}
	}
	return out
}

// Type returns the object's @type values. A single string and an array of
// strings both come back as a slice, because publishers use both.
func (o Object) Type() []string { return o.Strings("@type") }

// HasType reports whether the object declares the given @type. Matching ignores
// case and strips any "schema.org/" URL prefix from both sides.
func (o Object) HasType(typ string) bool {
	want := normType(typ)
	for _, t := range o.Type() {
		if normType(t) == want {
			return true
		}
	}
	return false
}

// normType reduces a type to its bare name: "https://schema.org/Person" and
// "Person" both become "person".
func normType(t string) string {
	t = strings.TrimSpace(t)
	if i := strings.LastIndexAny(t, "/#:"); i >= 0 && i < len(t)-1 {
		t = t[i+1:]
	}
	return strings.ToLower(t)
}

// ID returns the object's "@id", trimmed.
func (o Object) ID() string { return o.String("@id") }

// String returns a string-valued key, whitespace-normalised.
//
// An empty string, or a value that is present but empty — the
// "eventAttendanceMode": "" that schema.org validators reject and publishers
// emit anyway — reads as absent. Numbers and booleans are rendered rather than
// rejected, because a publisher writing "capacity": 250 instead of "250" is not
// worth losing a record over.
func (o Object) String(key string) string {
	v, ok := o[key]
	if !ok {
		return ""
	}
	return scalarString(v, 0)
}

// maxScalarDepth bounds how far [Object.String] follows nested objects and
// single-element arrays. encoding/json happens to reject input nested past
// ~10,000 levels, but relying on an undocumented limit in another package to
// keep this one from recursing is not a defence.
const maxScalarDepth = 32

func scalarString(v any, depth int) string {
	if depth > maxScalarDepth {
		return ""
	}
	switch t := v.(type) {
	case string:
		return field.Norm(t)
	case float64:
		// Render integers without a trailing ".0"; JSON has one number type.
		if t == float64(int64(t)) {
			return strconv.FormatInt(int64(t), 10)
		}
		return strconv.FormatFloat(t, 'f', -1, 64)
	case bool:
		return strconv.FormatBool(t)
	case nil:
		return ""
	case []any:
		// A single-element array where a string was expected is common.
		if len(t) == 1 {
			return scalarString(t[0], depth+1)
		}
		return ""
	case map[string]any:
		// Nested objects carry their label in "name" or "@id".
		o := Object(t)
		if s := scalarString(o["name"], depth+1); s != "" {
			return s
		}
		return scalarString(o["@id"], depth+1)
	default:
		return ""
	}
}

// Strings returns a key as a slice of strings, accepting either a bare string
// or an array, and normalising every entry.
//
// Entries are whitespace-trimmed and empties are dropped. That is what makes
// "sameAs": [" https://x.example ", "\n\thttps://y.example"] usable: the raw
// values do not resolve as URLs, and rejecting the whole object over leading
// whitespace would discard a real record.
func (o Object) Strings(key string) []string {
	v, ok := o[key]
	if !ok {
		return nil
	}
	var out []string
	add := func(s string) {
		if s = field.Norm(s); s != "" {
			out = append(out, s)
		}
	}
	switch t := v.(type) {
	case string:
		add(t)
	case []any:
		for _, e := range t {
			add(scalarString(e, 0))
		}
	default:
		add(scalarString(v, 0))
	}
	return out
}

// SameAs returns the "sameAs" URLs, trimmed and with empties dropped. It is
// [Object.Strings] under a name that documents the schema.org field these
// crawlers actually use to link a speaker to their profiles.
func (o Object) SameAs() []string { return o.Strings("sameAs") }

// Object returns a nested object value.
func (o Object) Object(key string) (Object, bool) {
	v, ok := o[key]
	if !ok {
		return nil, false
	}
	switch t := v.(type) {
	case map[string]any:
		return Object(t), true
	case []any:
		if len(t) == 1 {
			if m, ok := t[0].(map[string]any); ok {
				return Object(m), true
			}
		}
	}
	return nil, false
}

// Objects returns a key's nested objects, accepting either a single object or
// an array of them. Non-object entries are skipped rather than failing.
func (o Object) Objects(key string) []Object {
	v, ok := o[key]
	if !ok {
		return nil
	}
	switch t := v.(type) {
	case map[string]any:
		return []Object{Object(t)}
	case []any:
		var out []Object
		for _, e := range t {
			if m, ok := e.(map[string]any); ok {
				out = append(out, Object(m))
			}
		}
		return out
	}
	return nil
}

// Has reports whether a key is present, regardless of its value.
func (o Object) Has(key string) bool {
	_, ok := o[key]
	return ok
}

// Decode unmarshals the object into v, which must be a pointer to a struct.
//
// Use it only for fields whose types the publisher gets right. Fields that
// arrive as an empty-string enum or as a string-or-array union should be read
// through the accessors instead, which is why they exist.
func (o Object) Decode(v any) error {
	b, err := json.Marshal(map[string]any(o))
	if err != nil {
		return fmt.Errorf("jsonld: re-encode object: %w", err)
	}
	if err := json.Unmarshal(b, v); err != nil {
		return fmt.Errorf("jsonld: decode object into %T: %w", v, err)
	}
	return nil
}

// Person is the subset of schema.org/Person these crawlers use. Every field is
// tolerant of the union types publishers emit, so decoding never fails on a
// well-formed page.
type Person struct {
	// Name is the person's name.
	Name string
	// JobTitle is their title, if published.
	JobTitle string
	// Affiliation is the organisation name, flattened from either a string or a
	// nested Organization object.
	Affiliation string
	// URL is their profile URL on the publishing site.
	URL string
	// SameAs are external profile URLs, trimmed.
	SameAs []string
	// Description is the free-text bio.
	Description string
}

// PersonFrom reads a [Person] out of an object using the tolerant accessors.
// Prefer it to Decode for schema.org Person: it handles affiliation arriving as
// a string, as an object, or as a single-element array.
func PersonFrom(o Object) Person {
	p := Person{
		Name:        o.String("name"),
		JobTitle:    o.String("jobTitle"),
		Affiliation: o.String("affiliation"),
		URL:         o.String("url"),
		SameAs:      o.SameAs(),
		Description: o.String("description"),
	}
	if p.Affiliation == "" {
		if org, ok := o.Object("worksFor"); ok {
			p.Affiliation = org.String("name")
		}
	}
	return p
}

// Event is the subset of schema.org/Event these crawlers use.
type Event struct {
	// Name is the event or session title.
	Name string
	// StartDate and EndDate are the published times. They are left as text
	// here; convert with
	// [github.com/matt/energy-crawler/internal/parse/field.Date], which handles
	// the null sentinels.
	StartDate, EndDate string
	// LocationName is the venue, flattened from a nested Place if needed.
	LocationName string
	// URL is the event page.
	URL string
	// Description is the free-text summary.
	Description string
	// AttendanceMode is schema.org's eventAttendanceMode, exactly as published
	// — typically a full URL such as
	// "https://schema.org/OfflineEventAttendanceMode". It is frequently
	// published as the empty string, which reads as "" here rather than as an
	// invalid enum value that would fail a strict decode.
	AttendanceMode string
	// Performers are the speakers attached to the event.
	Performers []Person
}

// EventFrom reads an [Event] out of an object using the tolerant accessors.
func EventFrom(o Object) Event {
	e := Event{
		Name:      o.String("name"),
		StartDate: o.String("startDate"),
		EndDate:   o.String("endDate"),
		URL:       o.String("url"),
		// Carried through verbatim. Normalising it to a bare lowercase name
		// would stop it comparing equal to schema.org's own enum constants,
		// and the empty string stays empty rather than being given an invented
		// default: "unknown" and "the publisher left it blank" are the same
		// fact and should not be dressed up as a value.
		AttendanceMode: o.String("eventAttendanceMode"),
		Description:    o.String("description"),
		LocationName:   o.String("location"),
	}
	for _, p := range o.Objects("performer") {
		e.Performers = append(e.Performers, PersonFrom(p))
	}
	for _, p := range o.Objects("performers") {
		e.Performers = append(e.Performers, PersonFrom(p))
	}
	return e
}
