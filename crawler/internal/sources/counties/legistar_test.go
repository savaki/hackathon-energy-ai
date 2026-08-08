package counties_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/matt/energy-crawler/internal/core"
	"github.com/matt/energy-crawler/internal/sources/counties"
)

// legistarServer is an httptest fake of webapi.legistar.com serving the
// testdata fixtures, with pagination driven by $skip exactly as the live API
// does it. It records every request so tests can assert on the OData queries
// the crawler actually sent.
type legistarServer struct {
	*httptest.Server
	mu       sync.Mutex
	requests []string
}

func newLegistarServer(t *testing.T) *legistarServer {
	t.Helper()
	s := &legistarServer{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.requests = append(s.requests, r.URL.String())
		s.mu.Unlock()

		q := r.URL.Query()
		serve := func(name string) {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			_, _ = w.Write(fixture(t, name))
		}
		switch r.URL.Path {
		case "/v1/harriscountytx/Events":
			if !strings.HasPrefix(q.Get("$filter"), "EventDate ge datetime'") {
				http.Error(w, "missing OData date filter", http.StatusBadRequest)
				return
			}
			switch q.Get("$skip") {
			case "":
				serve("events_page1.json")
			case "2":
				serve("events_page2.json")
			default:
				_, _ = w.Write([]byte("[]"))
			}
		case "/v1/harriscountytx/Events/1203/EventItems":
			if q.Get("AgendaNote") != "1" || q.Get("MinutesNote") != "1" {
				http.Error(w, "notes not requested", http.StatusBadRequest)
				return
			}
			switch q.Get("$skip") {
			case "":
				serve("items_1203_page1.json")
			case "2":
				serve("items_1203_page2.json")
			default:
				_, _ = w.Write([]byte("[]"))
			}
		case "/v1/harriscountytx/Events/1205/EventItems":
			serve("items_1205.json")
		case "/v1/harriscountytx/Events/1224/EventItems":
			_, _ = w.Write([]byte("[]"))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(s.Server.Close)
	return s
}

// sawRequest reports whether any recorded request contains every fragment.
func (s *legistarServer) sawRequest(fragments ...string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, u := range s.requests {
		ok := true
		for _, f := range fragments {
			if !strings.Contains(u, f) {
				ok = false
				break
			}
		}
		if ok {
			return true
		}
	}
	return false
}

// harrisOnly narrows the catalog to the one client the fake serves.
func harrisOnly() []counties.Client {
	return []counties.Client{{
		Slug: "harriscountytx", Name: "Harris County",
		Jurisdiction: counties.JurisdictionCounty, State: "TX",
		PrimaryBodyID: 138, PrimaryBodyName: "Commissioners Court",
		Verified: counties.VerificationDate,
	}}
}

func newTestCrawler(srv *legistarServer) *counties.Crawler {
	return counties.NewLegistar(counties.Config{
		BaseURL: srv.URL,
		Clients: harrisOnly(),
		// PageSize 2 makes the 2-row fixtures full pages, so pagination is
		// exercised with data small enough to read.
		PageSize: 2,
	})
}

func TestLegistarNameAndSeeds(t *testing.T) {
	c := counties.NewLegistar(counties.Config{})
	if c.Name() != counties.NameLegistar || c.Name() != "counties.legistar" {
		t.Fatalf("Name() = %q", c.Name())
	}
	seeds := c.Seeds()
	if len(seeds) != 1 || seeds[0].Kind != core.KindDiscover || seeds[0].Source != "counties.legistar" {
		t.Fatalf("Seeds() = %+v", seeds)
	}
	if seeds[0].ID == "" {
		t.Fatal("seed job must carry a deterministic ID")
	}
	if c.RobotsRestricted() {
		t.Fatal("webapi.legistar.com serves no robots.txt; the posture is unrestricted")
	}
}

// TestLegistarFullCrawl drains the whole discover→fetch→parse graph against
// fixture pages and asserts on what landed in the object store — never on the
// Results alone, which cannot see cross-job collisions.
func TestLegistarFullCrawl(t *testing.T) {
	srv := newLegistarServer(t)
	store := newMemStore()
	state := newMemState()
	deps := testDeps(store, state)
	c := newTestCrawler(srv)

	runToCompletion(t, c, deps, c.Seeds()[0], 50)

	// The date window: no checkpoint, so from = now − 30d = 2026-07-09.
	if !srv.sawRequest("/v1/harriscountytx/Events?", "EventDate+ge+datetime%272026-07-09%27") {
		t.Errorf("first run did not filter from 2026-07-09; requests: %v", srv.requests)
	}
	// Pagination: the full first events page (2 rows at PageSize 2) must have
	// triggered a $skip=2 follow-up, and likewise for event 1203's items.
	if !srv.sawRequest("/v1/harriscountytx/Events?", "%24skip=2") {
		t.Error("full events page did not trigger a $skip follow-up")
	}
	if !srv.sawRequest("/v1/harriscountytx/Events/1203/EventItems", "%24skip=2") {
		t.Error("full items page did not trigger a $skip follow-up")
	}

	// agenda_event: one row per meeting.
	evs := store.recordsUnder(t, "records/counties/agenda_event/")
	if len(evs) != 3 {
		t.Fatalf("agenda_event records = %d, want 3", len(evs))
	}
	byEvent := map[int]counties.AgendaEvent{}
	ids := map[string]bool{}
	for _, e := range evs {
		if e.Source != "counties" || e.Dataset != "agenda_event" {
			t.Fatalf("bad envelope identity %s/%s", e.Source, e.Dataset)
		}
		if e.SourceURL == "" || e.ArtifactKey == "" || e.FetchedAt.IsZero() {
			t.Fatalf("envelope missing provenance: %+v", e)
		}
		if ids[e.RecordID] {
			t.Fatalf("duplicate RecordID %s", e.RecordID)
		}
		ids[e.RecordID] = true
		var p counties.AgendaEvent
		remarshal(t, e.Payload, &p)
		byEvent[p.EventID] = p
		if e.ObservedAt.IsZero() != p.LastModifiedAt.IsZero() {
			t.Errorf("event %d: ObservedAt must come from EventLastModifiedUtc", p.EventID)
		}
	}

	court := byEvent[1203]
	if court.MeetingDate != "2026-07-15" || court.MeetingTime != "10:00 AM" {
		t.Errorf("event 1203 date/time = %q %q", court.MeetingDate, court.MeetingTime)
	}
	if !court.PrimaryBody || court.BodyName != "Commissioners Court" {
		t.Errorf("event 1203 should be the primary body: %+v", court)
	}
	if court.Jurisdiction != counties.JurisdictionCounty || court.ClientName != "Harris County" {
		t.Errorf("event 1203 catalog denormalisation: %+v", court)
	}
	if !strings.Contains(court.AgendaFileURL, "1203_A_Commissioners_Court") {
		t.Errorf("event 1203 agenda URL = %q", court.AgendaFileURL)
	}
	if task := byEvent[1205]; task.PrimaryBody {
		t.Error("event 1205 is a task force, not the primary body")
	}
	if future := byEvent[1224]; future.MeetingDate != "2026-12-31" || future.AgendaFileURL != "" {
		t.Errorf("event 1224 = %+v", future)
	}

	// agenda_item: one row per item, energy signals derived.
	items := store.recordsUnder(t, "records/counties/agenda_item/")
	if len(items) != 4 {
		t.Fatalf("agenda_item records = %d, want 4", len(items))
	}
	byItem := map[int]counties.AgendaItem{}
	for _, e := range items {
		if ids[e.RecordID] {
			t.Fatalf("duplicate RecordID %s across datasets", e.RecordID)
		}
		ids[e.RecordID] = true
		var p counties.AgendaItem
		remarshal(t, e.Payload, &p)
		byItem[p.EventItemID] = p
	}

	// Procedural item: no matter, no signals.
	pledge := byItem[159101]
	if pledge.Title != "Pledges of Allegiance" || pledge.MatterID != 0 || pledge.EnergySignals.Matched() {
		t.Errorf("procedural item: %+v", pledge)
	}
	// Real TIRZ text tags tax_incentive — and its "0% MWBE Participation
	// Goal" clause must not tag megawatt.
	tirz := byItem[159104]
	if !reflect.DeepEqual(tirz.EnergySignals.Signals, []string{counties.SignalTaxIncentive}) {
		t.Errorf("TIRZ item signals = %v (terms %v)", tirz.EnergySignals.Signals, tirz.EnergySignals.Terms)
	}
	if !reflect.DeepEqual(tirz.EnergySignals.Terms, []string{"reinvestment zone"}) {
		t.Errorf("TIRZ item terms = %v", tirz.EnergySignals.Terms)
	}
	if !tirz.Consent || tirz.MatterFile != "26-3590" || tirz.MatterType != "Interlocal Agreement" {
		t.Errorf("TIRZ item matter fields: %+v", tirz)
	}
	// The kitchen-sink energy item fires every family it names.
	oncor := byItem[159106]
	wantSignals := []string{
		counties.SignalDataCenter, counties.SignalGeneration, counties.SignalGridInfrastructure,
		counties.SignalMegawatt, counties.SignalRoadUse, counties.SignalTaxIncentive,
	}
	if !reflect.DeepEqual(oncor.EnergySignals.Signals, wantSignals) {
		t.Errorf("oncor signals = %v, want %v", oncor.EnergySignals.Signals, wantSignals)
	}
	if oncor.MatterID != 37563 || oncor.MatterStatus != "Passed" || oncor.ActionName != "Adopted" {
		t.Errorf("oncor matter/action: %+v", oncor)
	}
	if oncor.BodyName != "Commissioners Court" || oncor.MeetingDate != "2026-07-15" ||
		!strings.Contains(oncor.AgendaFileURL, "1203_A_") {
		t.Errorf("oncor meeting denormalisation: %+v", oncor)
	}
	if oncor.AgendaNote != "Held over from the meeting of June 12." {
		t.Errorf("oncor agenda note = %q", oncor.AgendaNote)
	}
	// The water-line easement is exactly the precision trap: no signals.
	if w := byItem[160001]; w.EnergySignals.Matched() {
		t.Errorf("water line easement tagged %v (%v)", w.EnergySignals.Signals, w.EnergySignals.Terms)
	}

	// Checkpoint: the latest PAST meeting (2026-08-06). The placeholder
	// meeting on 2026-12-31 must not drag the cursor into the future.
	cp := state.checkpoint(counties.CheckpointKey("harriscountytx"))
	if !strings.Contains(cp, `"last_event_date":"2026-08-06"`) {
		t.Errorf("checkpoint = %s, want last_event_date 2026-08-06", cp)
	}

	// Raw artifacts were stored verbatim for every page fetched.
	if raws := store.keysUnder(t, "raw/counties/"); len(raws) != 6 {
		t.Errorf("raw artifacts = %d (%v), want 6 (2 events pages + 4 items pages)", len(raws), raws)
	}
}

// TestLegistarResume proves the second run queries from the checkpoint, not
// from the lookback window, and that resume is inclusive.
func TestLegistarResume(t *testing.T) {
	srv := newLegistarServer(t)
	store := newMemStore()
	state := newMemState()
	deps := testDeps(store, state)
	c := newTestCrawler(srv)

	runToCompletion(t, c, deps, c.Seeds()[0], 50)
	runToCompletion(t, c, deps, c.Seeds()[0], 50)

	if !srv.sawRequest("/v1/harriscountytx/Events?", "EventDate+ge+datetime%272026-08-06%27") {
		t.Errorf("resumed run did not filter from the checkpoint date; requests: %v", srv.requests)
	}
	// The cursor does not regress after the resumed run either.
	cp := state.checkpoint(counties.CheckpointKey("harriscountytx"))
	if !strings.Contains(cp, `"last_event_date":"2026-08-06"`) {
		t.Errorf("checkpoint after resume = %s", cp)
	}
}

// TestLegistarIdempotentReplay runs the identical job graph twice against one
// object store and requires byte-identical results: same part keys, same
// bytes, no duplicates. This is the Handle contract stated in core.Crawler.
func TestLegistarIdempotentReplay(t *testing.T) {
	srv := newLegistarServer(t)
	store := newMemStore()
	c := newTestCrawler(srv)

	// Fresh state each run so both runs compute the same window and therefore
	// the same jobs — which is what "the same Job twice" means.
	runToCompletion(t, c, testDeps(store, newMemState()), c.Seeds()[0], 50)
	before := store.snapshot(t, "records/")
	rawBefore := store.snapshot(t, "raw/")

	runToCompletion(t, c, testDeps(store, newMemState()), c.Seeds()[0], 50)
	after := store.snapshot(t, "records/")
	rawAfter := store.snapshot(t, "raw/")

	if !reflect.DeepEqual(keysOf(before), keysOf(after)) {
		t.Fatalf("replay changed the record keys:\nbefore %v\nafter  %v", keysOf(before), keysOf(after))
	}
	for k, b := range before {
		if !reflect.DeepEqual(b, after[k]) {
			t.Errorf("replay changed the bytes of %s", k)
		}
	}
	if !reflect.DeepEqual(keysOf(rawBefore), keysOf(rawAfter)) {
		t.Fatalf("replay changed the artifact keys:\nbefore %v\nafter  %v", keysOf(rawBefore), keysOf(rawAfter))
	}
}

func keysOf(m map[string][]byte) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// forbiddenHTTP fails the test if any request goes through it, making
// "refuses before contacting the host" a fact rather than an intention.
type forbiddenHTTP struct{ t *testing.T }

func (f forbiddenHTTP) Do(_ context.Context, req core.Request) (*core.Response, error) {
	f.t.Helper()
	f.t.Fatalf("an HTTP request was made to %s, but this job must be refused first", req.URL)
	return nil, nil
}

// TestLegistarRefusesUnknownClient: a fetch job naming a client outside the
// catalog is a bug or a poisoned queue message; it must fail loudly before
// any request is made rather than probe an arbitrary slug.
func TestLegistarRefusesUnknownClient(t *testing.T) {
	c := counties.NewLegistar(counties.Config{Clients: harrisOnly()})
	deps := testDeps(nil, nil)
	deps.HTTP = forbiddenHTTP{t: t}

	for _, params := range []map[string]string{
		{"doc": "events", "client": "bexarcountytx", "from": "2026-08-01", "skip": "0"},
		{"doc": "items", "client": "bexarcountytx", "event_id": "1", "skip": "0"},
	} {
		job := core.Job{Source: counties.NameLegistar, Kind: core.KindFetch, Params: params}
		if _, err := c.Handle(context.Background(), job, deps); err == nil ||
			!strings.Contains(err.Error(), "not in the catalog") {
			t.Errorf("params %v: err = %v, want catalog refusal", params, err)
		}
	}

	// Discover naming an uncatalogued client is refused the same way.
	job := core.Job{Source: counties.NameLegistar, Kind: core.KindDiscover,
		Params: map[string]string{"client": "bexarcountytx"}}
	if _, err := c.Handle(context.Background(), job, deps); err == nil ||
		!strings.Contains(err.Error(), "not in the catalog") {
		t.Errorf("discover: err = %v, want catalog refusal", err)
	}
}

// TestLegistarSurfacesAPIErrorObject pins the API's failure shape: errors
// arrive as a JSON object with a Message, not an array, sometimes under a 200.
// The fetch job must refuse to store it as if it were a page of meetings.
func TestLegistarSurfacesAPIErrorObject(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_, _ = w.Write(fixture(t, "error_unknown_client.json"))
	}))
	t.Cleanup(srv.Close)

	c := counties.NewLegistar(counties.Config{BaseURL: srv.URL, Clients: harrisOnly(), PageSize: 2})
	store := newMemStore()
	deps := testDeps(store, nil)

	job := core.Job{Source: counties.NameLegistar, Kind: core.KindFetch, Params: map[string]string{
		"doc": "events", "client": "harriscountytx", "from": "2026-08-01", "skip": "0",
	}}
	_, err := c.Handle(context.Background(), job, deps)
	if err == nil || !strings.Contains(err.Error(), "LegistarConnectionString") {
		t.Fatalf("err = %v, want the API's own message surfaced", err)
	}
	if keys := store.keysUnder(t, "raw/"); len(keys) != 0 {
		t.Errorf("an error body was stored as an artifact: %v", keys)
	}
}

// TestLegistarDiscoverClampsStaleCheckpoint: a cursor older than
// MaxLookbackDays is clamped rather than re-walking unbounded history.
func TestLegistarDiscoverClampsStaleCheckpoint(t *testing.T) {
	state := newMemState()
	if err := counties.SaveCheckpoint(context.Background(), state, "harriscountytx",
		counties.Checkpoint{LastEventDate: "2020-01-01"}); err != nil {
		t.Fatal(err)
	}
	c := counties.NewLegistar(counties.Config{Clients: harrisOnly(), MaxLookbackDays: 90})
	deps := testDeps(nil, state)
	deps.HTTP = forbiddenHTTP{t: t} // discover makes no requests

	res, err := c.Handle(context.Background(), core.Job{Source: counties.NameLegistar, Kind: core.KindDiscover}, deps)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.NextJobs) != 1 {
		t.Fatalf("NextJobs = %+v", res.NextJobs)
	}
	want := testNow.AddDate(0, 0, -90).Format("2006-01-02")
	if got := res.NextJobs[0].Params["from"]; got != want {
		t.Errorf("from = %q, want clamped %q", got, want)
	}
	log := deps.Log.(*capturingLogger)
	found := false
	log.mu.Lock()
	for _, line := range log.lines {
		if strings.Contains(line, "clamping") {
			found = true
		}
	}
	log.mu.Unlock()
	if !found {
		t.Error("clamping a stale checkpoint must be logged")
	}
}

// TestLegistarBadJobs: malformed params fail loudly with the job named.
func TestLegistarBadJobs(t *testing.T) {
	c := counties.NewLegistar(counties.Config{Clients: harrisOnly()})
	deps := testDeps(nil, nil)
	deps.HTTP = forbiddenHTTP{t: t}

	bad := []core.Job{
		{Source: counties.NameLegistar, Kind: "reticulate"},
		{Source: counties.NameLegistar, Kind: core.KindFetch,
			Params: map[string]string{"doc": "wat", "client": "harriscountytx", "skip": "0"}},
		{Source: counties.NameLegistar, Kind: core.KindFetch,
			Params: map[string]string{"doc": "events", "client": "harriscountytx", "from": "junk", "skip": "0"}},
		{Source: counties.NameLegistar, Kind: core.KindFetch,
			Params: map[string]string{"doc": "items", "client": "harriscountytx", "event_id": "-4", "skip": "0"}},
		{Source: counties.NameLegistar, Kind: core.KindParse,
			Params: map[string]string{"doc": "events", "client": "harriscountytx"}},
	}
	for _, job := range bad {
		if _, err := c.Handle(context.Background(), job, deps); err == nil {
			t.Errorf("job %s %v: expected an error", job.Kind, job.Params)
		}
	}
}

// TestLegistarURLShape pins the exact OData query the crawler emits, since the
// datetime” literal form is load-bearing (OData 3, verified live) and a quiet
// regression to another form would 400 in production only.
func TestLegistarURLShape(t *testing.T) {
	srv := newLegistarServer(t)
	store := newMemStore()
	deps := testDeps(store, nil)
	c := newTestCrawler(srv)

	job := core.Job{Source: counties.NameLegistar, Kind: core.KindFetch, Params: map[string]string{
		"doc": "events", "client": "harriscountytx", "from": "2026-07-09", "skip": "2",
	}}
	if _, err := c.Handle(context.Background(), job, deps); err != nil {
		t.Fatal(err)
	}
	want := "/v1/harriscountytx/Events?%24filter=EventDate+ge+datetime%272026-07-09%27&%24orderby=EventDate%2CEventId&%24skip=2&%24top=2"
	if !srv.sawRequest(want) {
		t.Errorf("events request not seen;\nwant %s\ngot  %v", want, srv.requests)
	}

	job = core.Job{Source: counties.NameLegistar, Kind: core.KindFetch, Params: map[string]string{
		"doc": "items", "client": "harriscountytx", "event_id": "1203", "skip": "0",
	}}
	if _, err := c.Handle(context.Background(), job, deps); err != nil {
		t.Fatal(err)
	}
	wantItems := "/v1/harriscountytx/Events/1203/EventItems?%24orderby=EventItemId&%24top=2&AgendaNote=1&MinutesNote=1"
	if !srv.sawRequest(wantItems) {
		t.Errorf("items request not seen;\nwant %s\ngot  %v", wantItems, srv.requests)
	}
}
