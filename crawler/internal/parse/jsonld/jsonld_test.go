package jsonld_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/matt/energy-crawler/internal/parse/jsonld"
)

// conferencePage reproduces what a real conference agenda emits: many separate
// ld+json blocks rather than one, a @graph wrapper, a top-level array, an
// empty-string enum, whitespace inside sameAs URLs, a charset parameter on the
// script type, a CDATA-wrapped block, one block of broken JSON, and an
// unrelated non-JSON-LD script that must be ignored.
const conferencePage = `
<html><head>
<script type="application/json">{"not":"ld+json"}</script>
<script>var analytics = {"id": 1};</script>

<script type="application/ld+json">
{
  "@context": "https://schema.org",
  "@type": "Event",
  "name": "Grid Reliability Summit",
  "startDate": "2027-06-01T09:00:00-05:00",
  "eventAttendanceMode": "",
  "location": {"@type": "Place", "name": "Austin Convention Center"},
  "performer": [
    {"@type": "Person", "name": "David Roop", "worksFor": {"@type": "Organization", "name": "Mitsubishi Electric Power Products, Inc."}}
  ]
}
</script>

<script type="application/ld+json; charset=utf-8">
{
  "@context": "https://schema.org",
  "@graph": [
    {"@type": "Person", "name": "Jane Doe", "jobTitle": "VP Transmission",
     "sameAs": ["  https://example.com/jane  ", "\n\thttps://linkedin.example/in/jane\t", "   ", ""]},
    {"@type": "Person", "name": "John Smith", "affiliation": "Oncor"},
    {"@type": "https://schema.org/Person", "name": "Prefixed Type"}
  ]
}
</script>

<script type="application/ld+json">
[
  {"@type": "Event", "name": "Storage 101", "startDate": "1-1-1900"},
  {"@type": "Event", "name": "Interconnection Queue Deep Dive"}
]
</script>

<script type="application/ld+json">//<![CDATA[
{"@type": "Organization", "name": "Texas Grid Association", "numberOfEmployees": 42}
//]]></script>

<script type="application/ld+json">
{ this is not valid json at all }
</script>

<script type="application/ld+json">
{"@type": "BreadcrumbList", "itemListElement": []}
</script>
</head><body></body></html>`

func TestExtractBlocks_returnsEveryBlockOnThePage(t *testing.T) {
	t.Parallel()
	blocks, err := jsonld.ExtractBlocks(strings.NewReader(conferencePage))
	if err != nil {
		t.Fatalf("ExtractBlocks: %v", err)
	}
	// Six ld+json scripts; the application/json and bare <script> are not.
	if len(blocks) != 6 {
		t.Fatalf("got %d blocks, want 6", len(blocks))
	}
	for i, b := range blocks {
		if b.Index != i {
			t.Errorf("block %d has Index %d", i, b.Index)
		}
		if len(b.Raw) == 0 {
			t.Errorf("block %d has no Raw", i)
		}
	}
}

func TestExtractBlocks_manyBlocksScalesToTheRealPage(t *testing.T) {
	t.Parallel()
	// One site in scope emits 46 blocks. Prove nothing caps out below that.
	var sb strings.Builder
	sb.WriteString("<html><head>")
	const n = 46
	for i := range n {
		fmt.Fprintf(&sb, `<script type="application/ld+json">{"@type":"Person","name":"Speaker %d"}</script>`, i)
	}
	sb.WriteString("</head><body></body></html>")

	blocks, err := jsonld.ExtractBlocks(strings.NewReader(sb.String()))
	if err != nil {
		t.Fatalf("ExtractBlocks: %v", err)
	}
	if len(blocks) != n {
		t.Fatalf("got %d blocks, want %d", len(blocks), n)
	}
	objs, err := jsonld.ExtractString(sb.String())
	if err != nil {
		t.Fatalf("ExtractString: %v", err)
	}
	people := jsonld.FilterType(objs, "Person")
	if len(people) != n {
		t.Fatalf("got %d Person objects, want %d", len(people), n)
	}
	if people[45].String("name") != "Speaker 45" {
		t.Errorf("last person = %q", people[45].String("name"))
	}
}

func TestExtract_graphWrapperIsFlattened(t *testing.T) {
	t.Parallel()
	objs, err := jsonld.ExtractString(conferencePage)
	if err != nil {
		t.Fatalf("ExtractString: %v", err)
	}
	people := jsonld.FilterType(objs, "Person")
	// Three from the @graph plus one nested performer is NOT included (nested
	// objects are not flattened into the top level), so three.
	names := make([]string, 0, len(people))
	for _, p := range people {
		names = append(names, p.String("name"))
	}
	want := []string{"Jane Doe", "John Smith", "Prefixed Type"}
	if len(names) != len(want) {
		t.Fatalf("Person names = %v, want %v", names, want)
	}
	for i := range want {
		if names[i] != want[i] {
			t.Errorf("names[%d] = %q, want %q", i, names[i], want[i])
		}
	}
}

func TestExtract_topLevelArrayIsFlattened(t *testing.T) {
	t.Parallel()
	objs, _ := jsonld.ExtractString(conferencePage)
	events := jsonld.FilterType(objs, "Event")
	var names []string
	for _, e := range events {
		names = append(names, e.String("name"))
	}
	want := []string{"Grid Reliability Summit", "Storage 101", "Interconnection Queue Deep Dive"}
	if len(names) != len(want) {
		t.Fatalf("Event names = %v, want %v", names, want)
	}
	for i := range want {
		if names[i] != want[i] {
			t.Errorf("names[%d] = %q, want %q", i, names[i], want[i])
		}
	}
}

func TestExtract_sameAsWhitespaceIsTrimmedAndEmptiesDropped(t *testing.T) {
	t.Parallel()
	objs, _ := jsonld.ExtractString(conferencePage)
	people := jsonld.FilterType(objs, "Person")
	var jane jsonld.Object
	for _, p := range people {
		if p.String("name") == "Jane Doe" {
			jane = p
		}
	}
	if jane == nil {
		t.Fatal("Jane Doe not found")
	}
	got := jane.SameAs()
	want := []string{"https://example.com/jane", "https://linkedin.example/in/jane"}
	if len(got) != len(want) {
		t.Fatalf("SameAs = %#v, want %#v — whitespace-only entries should be dropped", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("SameAs[%d] = %q, want %q", i, got[i], want[i])
		}
		if strings.TrimSpace(got[i]) != got[i] {
			t.Errorf("SameAs[%d] = %q still carries whitespace", i, got[i])
		}
	}
}

func TestExtract_emptyStringEnumIsTolerated(t *testing.T) {
	t.Parallel()
	objs, _ := jsonld.ExtractString(conferencePage)
	events := jsonld.FilterType(objs, "Event")
	summit := events[0]
	// The field is present but empty. It must read as absent, not as a bogus
	// enum value, and must not have failed the block.
	if !summit.Has("eventAttendanceMode") {
		t.Fatal("the key should still be present")
	}
	if got := summit.String("eventAttendanceMode"); got != "" {
		t.Errorf("eventAttendanceMode = %q, want empty", got)
	}
	ev := jsonld.EventFrom(summit)
	if ev.AttendanceMode != "" {
		t.Errorf("AttendanceMode = %q, want empty rather than an invented default", ev.AttendanceMode)
	}
	if ev.Name != "Grid Reliability Summit" {
		t.Errorf("Name = %q", ev.Name)
	}
}

func TestExtractBlocks_oneMalformedBlockDoesNotLoseTheOthers(t *testing.T) {
	t.Parallel()
	blocks, err := jsonld.ExtractBlocks(strings.NewReader(conferencePage))
	if err != nil {
		t.Fatalf("ExtractBlocks returned a fatal error for a malformed block: %v", err)
	}
	errs := jsonld.Errors(blocks)
	if len(errs) != 1 {
		t.Fatalf("got %d block errors, want exactly 1: %v", len(errs), errs)
	}
	var be *jsonld.BlockError
	if !errors.As(errs[0], &be) {
		t.Fatalf("error %v is not a *BlockError", errs[0])
	}
	if be.Index != 4 {
		t.Errorf("BlockError.Index = %d, want 4", be.Index)
	}
	if be.Sample == "" {
		t.Error("BlockError should carry a sample of the offending text")
	}
	if !strings.Contains(be.Error(), "block 4") {
		t.Errorf("BlockError.Error() = %q, should name the block", be.Error())
	}
	// And the good blocks are all still there.
	objs, _ := jsonld.ExtractString(conferencePage)
	if len(objs) < 7 {
		t.Errorf("got %d objects, want the other blocks to have survived", len(objs))
	}
}

func TestExtract_cdataWrappedBlock(t *testing.T) {
	t.Parallel()
	objs, _ := jsonld.ExtractString(conferencePage)
	orgs := jsonld.FilterType(objs, "Organization")
	if len(orgs) != 1 {
		t.Fatalf("got %d Organization objects, want 1 — the CDATA wrapper was not stripped", len(orgs))
	}
	if got := orgs[0].String("name"); got != "Texas Grid Association" {
		t.Errorf("name = %q", got)
	}
	// A JSON number read through String renders without a trailing .0.
	if got := orgs[0].String("numberOfEmployees"); got != "42" {
		t.Errorf("numberOfEmployees = %q, want 42", got)
	}
}

func TestObject_typeMatching(t *testing.T) {
	t.Parallel()
	objs, _ := jsonld.ExtractString(conferencePage)
	people := jsonld.FilterType(objs, "Person")
	// "https://schema.org/Person" must match the bare name.
	found := false
	for _, p := range people {
		if p.String("name") == "Prefixed Type" {
			found = true
		}
	}
	if !found {
		t.Error("a fully-qualified schema.org @type URL did not match the bare type name")
	}
	// Case-insensitive both ways.
	if len(jsonld.FilterType(objs, "person")) != len(people) {
		t.Error("type matching should ignore case")
	}
	if len(jsonld.FilterType(objs, "https://schema.org/Person")) != len(people) {
		t.Error("type matching should ignore a schema.org URL prefix")
	}
	if len(jsonld.FilterType(objs, "NoSuchType")) != 0 {
		t.Error("FilterType matched a type that is not present")
	}
	types := jsonld.Types(objs)
	if len(types) == 0 {
		t.Error("Types returned nothing")
	}
}

func TestObject_accessorsHandleUnionTypes(t *testing.T) {
	t.Parallel()
	const page = `<script type="application/ld+json">{
	  "@type": ["Person", "Author"],
	  "@id": "  https://example.com/p/1  ",
	  "name": "Union Person",
	  "sameAs": "https://single.example/profile",
	  "knowsAbout": ["a", "b"],
	  "worksFor": [{"@type": "Organization", "name": "Wrapped In An Array"}],
	  "rating": 4.5,
	  "verified": true,
	  "nothing": null,
	  "nested": {"@type": "Thing", "name": "Nested Name"}
	}</script>`
	objs, err := jsonld.ExtractString(page)
	if err != nil {
		t.Fatalf("ExtractString: %v", err)
	}
	if len(objs) != 1 {
		t.Fatalf("got %d objects", len(objs))
	}
	o := objs[0]

	if !o.HasType("Person") || !o.HasType("Author") {
		t.Errorf("Type = %v, want both entries of the array", o.Type())
	}
	if got := o.ID(); got != "https://example.com/p/1" {
		t.Errorf("ID = %q, want it trimmed", got)
	}
	// A bare string where an array was expected.
	if got := o.SameAs(); len(got) != 1 || got[0] != "https://single.example/profile" {
		t.Errorf("SameAs = %v, want a one-element slice", got)
	}
	if got := o.Strings("knowsAbout"); len(got) != 2 {
		t.Errorf("Strings = %v, want 2", got)
	}
	// A single-element array where an object was expected.
	org, ok := o.Object("worksFor")
	if !ok || org.String("name") != "Wrapped In An Array" {
		t.Errorf("Object(worksFor) = %v, %v", org, ok)
	}
	// Numbers and booleans render rather than failing.
	if got := o.String("rating"); got != "4.5" {
		t.Errorf("rating = %q, want 4.5", got)
	}
	if got := o.String("verified"); got != "true" {
		t.Errorf("verified = %q", got)
	}
	if got := o.String("nothing"); got != "" {
		t.Errorf("null = %q, want empty", got)
	}
	// A nested object renders as its name.
	if got := o.String("nested"); got != "Nested Name" {
		t.Errorf("nested = %q, want its name", got)
	}
	if got := o.String("absent"); got != "" {
		t.Errorf("absent key = %q", got)
	}
	if o.Has("absent") {
		t.Error("Has reported an absent key as present")
	}
	if got := o.Strings("absent"); got != nil {
		t.Errorf("Strings(absent) = %v, want nil", got)
	}
	if _, ok := o.Object("absent"); ok {
		t.Error("Object(absent) reported ok")
	}
	if got := o.Objects("absent"); got != nil {
		t.Errorf("Objects(absent) = %v, want nil", got)
	}
}

func TestPersonFrom_flattensAffiliation(t *testing.T) {
	t.Parallel()
	objs, _ := jsonld.ExtractString(conferencePage)
	events := jsonld.FilterType(objs, "Event")
	ev := jsonld.EventFrom(events[0])
	if len(ev.Performers) != 1 {
		t.Fatalf("performers = %v, want 1", ev.Performers)
	}
	p := ev.Performers[0]
	if p.Name != "David Roop" {
		t.Errorf("Name = %q", p.Name)
	}
	// worksFor is a nested Organization; the company name — including its
	// comma — must come through.
	if want := "Mitsubishi Electric Power Products, Inc."; p.Affiliation != want {
		t.Errorf("Affiliation = %q, want %q", p.Affiliation, want)
	}
	// location is a nested Place.
	if ev.LocationName != "Austin Convention Center" {
		t.Errorf("LocationName = %q", ev.LocationName)
	}
	if ev.StartDate == "" {
		t.Error("StartDate should be carried through as text for field.Date")
	}
}

func TestPersonFrom_directAffiliationString(t *testing.T) {
	t.Parallel()
	objs, _ := jsonld.ExtractString(conferencePage)
	for _, o := range jsonld.FilterType(objs, "Person") {
		if o.String("name") == "John Smith" {
			p := jsonld.PersonFrom(o)
			if p.Affiliation != "Oncor" {
				t.Errorf("Affiliation = %q, want Oncor", p.Affiliation)
			}
			return
		}
	}
	t.Fatal("John Smith not found")
}

func TestObject_decodeIntoStruct(t *testing.T) {
	t.Parallel()
	objs, _ := jsonld.ExtractString(conferencePage)
	orgs := jsonld.FilterType(objs, "Organization")
	var got struct {
		Name              string `json:"name"`
		NumberOfEmployees int    `json:"numberOfEmployees"`
	}
	if err := orgs[0].Decode(&got); err != nil {
		t.Fatalf("Decode: %v", err)
	}
	if got.Name != "Texas Grid Association" || got.NumberOfEmployees != 42 {
		t.Errorf("decoded = %+v", got)
	}
	// Decoding into a mismatched type errors rather than panicking.
	var bad struct {
		Name int `json:"name"`
	}
	if err := orgs[0].Decode(&bad); err == nil {
		t.Error("expected a decode error for a type mismatch")
	}
}

func TestExtractOne(t *testing.T) {
	t.Parallel()
	got, ok, err := jsonld.ExtractOne(strings.NewReader(conferencePage), "Event")
	if err != nil || !ok {
		t.Fatalf("ExtractOne = %v, %v, %v", got, ok, err)
	}
	if got.String("name") != "Grid Reliability Summit" {
		t.Errorf("name = %q", got.String("name"))
	}
	if _, ok, err := jsonld.ExtractOne(strings.NewReader(conferencePage), "NoSuchType"); err != nil || ok {
		t.Errorf("ExtractOne for a missing type = %v, %v", ok, err)
	}
	_, _, err = jsonld.ExtractOne(strings.NewReader("<html><body>nothing</body></html>"), "Event")
	if !errors.Is(err, jsonld.ErrNoBlocks) {
		t.Errorf("err = %v, want ErrNoBlocks", err)
	}
}

func TestExtract_ignoresNonLDJSONScripts(t *testing.T) {
	t.Parallel()
	const page = `<html><head>
	<script type="application/json">{"@type":"Person","name":"Not LD"}</script>
	<script type="text/javascript">var x = {"@type":"Person"};</script>
	<script>bare</script>
	</head></html>`
	objs, err := jsonld.ExtractString(page)
	if err != nil {
		t.Fatalf("ExtractString: %v", err)
	}
	if len(objs) != 0 {
		t.Errorf("got %d objects from non-ld+json scripts: %v", len(objs), objs)
	}
}

func TestExtract_edgeCases(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		page     string
		wantObjs int
	}{
		{"empty block", `<script type="application/ld+json"></script>`, 0},
		{"whitespace block", `<script type="application/ld+json">   </script>`, 0},
		{"json null", `<script type="application/ld+json">null</script>`, 0},
		{"json string", `<script type="application/ld+json">"just a string"</script>`, 0},
		{"json number", `<script type="application/ld+json">42</script>`, 0},
		{"empty array", `<script type="application/ld+json">[]</script>`, 0},
		{"empty object", `<script type="application/ld+json">{}</script>`, 1},
		{"empty graph falls back to the wrapper", `<script type="application/ld+json">{"@graph":[]}</script>`, 1},
		{"nested graph", `<script type="application/ld+json">{"@graph":{"@graph":[{"@type":"Person"}]}}</script>`, 1},
		{"array of arrays", `<script type="application/ld+json">[[{"@type":"Person"}]]</script>`, 1},
		{"uppercase mime", `<script type="APPLICATION/LD+JSON">{"@type":"Person"}</script>`, 1},
		{"mime with spaces", `<script type=" application/ld+json ">{"@type":"Person"}</script>`, 1},
		{"html comment wrapper", `<script type="application/ld+json"><!--{"@type":"Person"}--></script>`, 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			objs, err := jsonld.ExtractString(tt.page)
			if err != nil {
				t.Fatalf("ExtractString: %v", err)
			}
			if len(objs) != tt.wantObjs {
				t.Errorf("got %d objects, want %d: %v", len(objs), tt.wantObjs, objs)
			}
		})
	}
}

func TestExtract_deeplyNestedGraphIsBounded(t *testing.T) {
	t.Parallel()
	// A pathological document must terminate rather than recursing forever.
	body := `{"@type":"Person","name":"deep"}`
	for range 100 {
		body = `{"@graph":` + body + `}`
	}
	page := `<script type="application/ld+json">` + body + `</script>`
	objs, err := jsonld.ExtractString(page)
	if err != nil {
		t.Fatalf("ExtractString: %v", err)
	}
	_ = objs // the point is that it returned at all
}

func FuzzExtract_neverPanics(f *testing.F) {
	f.Add(conferencePage)
	f.Add(`<script type="application/ld+json">{"@graph":[]}</script>`)
	f.Add(`<script type="application/ld+json">[[[[[]]]]]</script>`)
	f.Add(`<script type="application/ld+json">{`)
	f.Add("")
	f.Fuzz(func(t *testing.T, s string) {
		if len(s) > 1<<16 {
			t.Skip()
		}
		objs, err := jsonld.ExtractString(s)
		if err != nil {
			return
		}
		for _, o := range objs {
			_ = o.Type()
			_ = o.SameAs()
			_ = o.String("name")
			_ = o.Strings("sameAs")
			_, _ = o.Object("worksFor")
			_ = o.Objects("performer")
			_ = jsonld.PersonFrom(o)
			_ = jsonld.EventFrom(o)
		}
	})
}

func TestBlockError_unwrapsToTheDecodeError(t *testing.T) {
	t.Parallel()
	blocks, err := jsonld.ExtractBlocks(strings.NewReader(
		`<script type="application/ld+json">{ broken }</script>`))
	if err != nil {
		t.Fatalf("ExtractBlocks: %v", err)
	}
	if len(blocks) != 1 || blocks[0].Err == nil {
		t.Fatalf("blocks = %+v, want one failed block", blocks)
	}
	var be *jsonld.BlockError
	if !errors.As(blocks[0].Err, &be) {
		t.Fatalf("Err = %v, want *BlockError", blocks[0].Err)
	}
	inner := errors.Unwrap(be)
	if inner == nil {
		t.Fatal("BlockError should unwrap to the underlying decode error")
	}
	var syn *json.SyntaxError
	if !errors.As(be, &syn) {
		t.Errorf("BlockError should expose the json.SyntaxError, got %T", inner)
	}
}

func TestExtract_typedGraphWrapperIsKeptAlongsideItsMembers(t *testing.T) {
	t.Parallel()
	// A bare container is dropped in favour of its members...
	bare := `<script type="application/ld+json">
	{"@context":"https://schema.org","@graph":[{"@type":"Person","name":"A"}]}</script>`
	objs, err := jsonld.ExtractString(bare)
	if err != nil {
		t.Fatalf("ExtractString: %v", err)
	}
	if len(objs) != 1 || objs[0].String("name") != "A" {
		t.Errorf("bare wrapper produced %v, want just the member", objs)
	}

	// ...but a wrapper that declares its own @type is itself a record.
	typed := `<script type="application/ld+json">
	{"@type":"WebPage","name":"Agenda","@graph":[{"@type":"Person","name":"B"}]}</script>`
	objs, err = jsonld.ExtractString(typed)
	if err != nil {
		t.Fatalf("ExtractString: %v", err)
	}
	if len(objs) != 2 {
		t.Fatalf("typed wrapper produced %d objects, want 2", len(objs))
	}
	if !objs[0].HasType("WebPage") || objs[0].String("name") != "Agenda" {
		t.Errorf("objs[0] = %v, want the WebPage wrapper", objs[0])
	}
	if !objs[1].HasType("Person") || objs[1].String("name") != "B" {
		t.Errorf("objs[1] = %v, want the graph member", objs[1])
	}
	if len(jsonld.FilterType(objs, "Person")) != 1 {
		t.Error("the graph member should still be reachable by type")
	}
}

func TestExtractOne_distinguishesNoJSONLDFromAllBlocksBroken(t *testing.T) {
	t.Parallel()
	// No JSON-LD at all.
	_, ok, err := jsonld.ExtractOne(strings.NewReader("<html><body>nothing</body></html>"), "Event")
	if ok || !errors.Is(err, jsonld.ErrNoBlocks) {
		t.Errorf("no-JSON-LD page = %v, %v; want ErrNoBlocks", ok, err)
	}

	// JSON-LD present but every block broken: a publisher regression, and it
	// must not look identical to "this page has none".
	broken := `<html><head>
	<script type="application/ld+json">{ broken one }</script>
	<script type="application/ld+json">{ broken two }</script>
	</head></html>`
	_, ok, err = jsonld.ExtractOne(strings.NewReader(broken), "Event")
	if ok {
		t.Error("ExtractOne reported a match in a page of broken blocks")
	}
	if err == nil {
		t.Fatal("all-blocks-broken should report an error, not silence")
	}
	if errors.Is(err, jsonld.ErrNoBlocks) {
		t.Error("all-blocks-broken must not be reported as ErrNoBlocks")
	}
	var be *jsonld.BlockError
	if !errors.As(err, &be) {
		t.Errorf("error %v should expose the underlying BlockError", err)
	}

	// A page with good blocks but no matching type is neither: no error.
	good := `<script type="application/ld+json">{"@type":"Person","name":"A"}</script>`
	_, ok, err = jsonld.ExtractOne(strings.NewReader(good), "Event")
	if ok || err != nil {
		t.Errorf("no-match page = %v, %v; want false, nil", ok, err)
	}
}

func TestEventFrom_attendanceModeIsCarriedThroughVerbatim(t *testing.T) {
	t.Parallel()
	const page = `<script type="application/ld+json">{
	  "@type":"Event","name":"Hybrid Summit",
	  "eventAttendanceMode":"https://schema.org/OfflineEventAttendanceMode"}</script>`
	objs, err := jsonld.ExtractString(page)
	if err != nil {
		t.Fatalf("ExtractString: %v", err)
	}
	ev := jsonld.EventFrom(objs[0])
	const want = "https://schema.org/OfflineEventAttendanceMode"
	if ev.AttendanceMode != want {
		t.Errorf("AttendanceMode = %q, want %q — it must stay comparable to the schema.org constant",
			ev.AttendanceMode, want)
	}
}

func TestObject_stringDoesNotRecurseWithoutBound(t *testing.T) {
	t.Parallel()
	// Deeply nested "name" chains must terminate on this package's own limit,
	// not on an undocumented one inside encoding/json.
	body := `{"name":"bottom"}`
	for range 500 {
		body = `{"name":` + body + `}`
	}
	page := `<script type="application/ld+json">{"@type":"Person","x":` + body + `}</script>`
	objs, err := jsonld.ExtractString(page)
	if err != nil {
		t.Fatalf("ExtractString: %v", err)
	}
	if len(objs) != 1 {
		t.Fatalf("got %d objects", len(objs))
	}
	// The point is that it returns rather than recursing without a bound.
	if got := objs[0].String("x"); got != "" {
		t.Errorf("String on an over-deep chain = %q, want empty", got)
	}
}

func TestExtractBlocks_blockCountIsBounded(t *testing.T) {
	t.Parallel()
	var sb strings.Builder
	sb.WriteString("<html><head>")
	for range jsonld.MaxBlocks + 500 {
		sb.WriteString(`<script type="application/ld+json">{"@type":"Person"}</script>`)
	}
	sb.WriteString("</head></html>")
	blocks, err := jsonld.ExtractBlocks(strings.NewReader(sb.String()))
	if err != nil {
		t.Fatalf("ExtractBlocks: %v", err)
	}
	if len(blocks) != jsonld.MaxBlocks {
		t.Errorf("got %d blocks, want the cap of %d", len(blocks), jsonld.MaxBlocks)
	}
}
