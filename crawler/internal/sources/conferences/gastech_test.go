package conferences_test

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/matt/energy-crawler/internal/core"
	"github.com/matt/energy-crawler/internal/sources/conferences"
)

// gastechServer serves the captured agenda for any eventName, recording which
// slugs were asked for.
func gastechServer(t *testing.T, body []byte) (*httptest.Server, *[]string) {
	t.Helper()
	var asked []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked = append(asked, r.URL.Query().Get("eventName"))
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_, _ = w.Write(body)
	}))
	t.Cleanup(srv.Close)
	return srv, &asked
}

func gastechCrawler(t *testing.T, srv *httptest.Server, events ...conferences.GastechEvent) *conferences.GastechCrawler {
	t.Helper()
	if len(events) == 0 {
		events = []conferences.GastechEvent{{Slug: "gastech-2026", Name: "Gastech 2026", Organiser: "dmg::events"}}
	}
	return conferences.NewGastech(conferences.GastechConfig{
		AgendaURL: srv.URL + "/AgendaList/GetAllAgendaDataAllGastech",
		Events:    events,
	})
}

func TestGastechCrawler_contract(t *testing.T) {
	t.Parallel()

	c := conferences.NewGastech(conferences.GastechConfig{})
	if c.Name() != conferences.GastechName {
		t.Errorf("Name() = %q, want %q", c.Name(), conferences.GastechName)
	}
	if c.RobotsRestricted() {
		t.Error("RobotsRestricted() = true; conferenceapiagenda.s.cmshelp.dk served no robots.txt (404)")
	}
	if len(c.Seeds()) == 0 {
		t.Error("Seeds() is empty; the source could never be started")
	}
	if got := len(c.Config().Events); got != len(conferences.DefaultGastechEvents) {
		t.Errorf("default events = %d, want %d", got, len(conferences.DefaultGastechEvents))
	}
	for _, e := range c.Config().Events {
		if e.Slug == "" {
			t.Error("a configured event has an empty slug")
		}
		if e.Name == "" {
			t.Errorf("event %q has no display name after defaulting", e.Slug)
		}
	}
}

func TestGastechCrawler_agendaURLCarriesTheSlug(t *testing.T) {
	t.Parallel()

	c := conferences.NewGastech(conferences.GastechConfig{})
	got, err := c.AgendaURL("egypes-2026")
	if err != nil {
		t.Fatalf("AgendaURL: %v", err)
	}
	u, err := url.Parse(got)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if u.Query().Get("eventName") != "egypes-2026" {
		t.Errorf("eventName = %q, want egypes-2026 (URL %s)", u.Query().Get("eventName"), got)
	}
}

func TestGastechCrawler_discoverFansOutOnePerConfiguredEvent(t *testing.T) {
	t.Parallel()

	srv, _ := gastechServer(t, fixture(t, "gastech_agenda.json"))
	c := gastechCrawler(t, srv,
		conferences.GastechEvent{Slug: "gastech-2026"},
		conferences.GastechEvent{Slug: "egypes-2026"},
	)
	env := testDeps(t, nil)

	res, err := c.Handle(context.Background(), core.Job{Source: conferences.GastechName, Kind: core.KindDiscover}, env.Deps)
	if err != nil {
		t.Fatalf("discover: %v", err)
	}
	var slugs []string
	for _, j := range res.NextJobs {
		if j.Kind != core.KindFetch {
			t.Errorf("discover produced a %s job, want fetch", j.Kind)
		}
		slugs = append(slugs, j.Params[conferences.ParamEvent])
	}
	if want := []string{"gastech-2026", "egypes-2026"}; !slices.Equal(slugs, want) {
		t.Errorf("fan-out = %v, want %v", slugs, want)
	}

	t.Run("naming one event narrows the fan-out", func(t *testing.T) {
		res, err := c.Handle(context.Background(), core.Job{
			Source: conferences.GastechName, Kind: core.KindDiscover,
			Params: map[string]string{conferences.ParamEvent: "egypes-2026"},
		}, env.Deps)
		if err != nil {
			t.Fatalf("discover: %v", err)
		}
		if len(res.NextJobs) != 1 || res.NextJobs[0].Params[conferences.ParamEvent] != "egypes-2026" {
			t.Errorf("narrowed discover = %+v, want one egypes-2026 fetch", res.NextJobs)
		}
	})

	t.Run("an unconfigured event is a configuration error, not an empty run", func(t *testing.T) {
		_, err := c.Handle(context.Background(), core.Job{
			Source: conferences.GastechName, Kind: core.KindDiscover,
			Params: map[string]string{conferences.ParamEvent: "nope-2030"},
		}, env.Deps)
		if err == nil {
			t.Fatal("discover for an unconfigured event succeeded; a silent no-op is indistinguishable from a quiet day")
		}
	})
}

// The whole point of the design: one request per event yields sessions AND
// speakers, and the records land in three datasets.
func TestGastechCrawler_endToEndEmitsEventSessionAndSpeakerRecords(t *testing.T) {
	t.Parallel()

	srv, asked := gastechServer(t, fixture(t, "gastech_agenda.json"))
	c := gastechCrawler(t, srv)
	store := newMemStore()
	env := testDeps(t, store)

	results := runToCompletion(t, c, env.Deps, core.Job{Source: conferences.GastechName, Kind: core.KindDiscover}, 20)
	if len(results) != 3 {
		t.Fatalf("ran %d jobs, want 3 (discover + fetch + parse)", len(results))
	}
	if want := []string{"gastech-2026"}; !slices.Equal(*asked, want) {
		t.Errorf("requested eventName values = %v, want %v", *asked, want)
	}

	for _, ds := range []string{conferences.DatasetEvent, conferences.DatasetSession, conferences.DatasetSpeaker} {
		prefix := "records/" + conferences.Source + "/" + ds + "/"
		if got := store.recordsUnder(t, prefix); len(got) == 0 {
			t.Errorf("dataset %s emitted no records", ds)
		}
	}

	events := store.recordsUnder(t, "records/conferences/event/")
	if len(events) != 1 {
		t.Fatalf("event records = %d, want 1", len(events))
	}
	var ev conferences.EventRecord
	remarshal(t, events[0].Payload, &ev)
	if ev.Slug != "gastech-2026" || ev.Publisher != conferences.GastechPublisher {
		t.Errorf("event = %+v, want slug gastech-2026 publisher gastech", ev)
	}
	if ev.EventID != "202" {
		t.Errorf("EventID = %q, want 202", ev.EventID)
	}
	if ev.SessionCount != 5 {
		t.Errorf("SessionCount = %d, want 5", ev.SessionCount)
	}
	if !ev.DatesDerived {
		t.Error("DatesDerived = false; the API publishes no event dates, they are computed from the sessions")
	}
	if ev.TimeBasis != conferences.TimeBasisLocalWallClock {
		t.Errorf("TimeBasis = %q, want %q", ev.TimeBasis, conferences.TimeBasisLocalWallClock)
	}
	if len(ev.Rooms) == 0 || len(ev.Tracks) == 0 {
		t.Errorf("Rooms=%v Tracks=%v, want both populated", ev.Rooms, ev.Tracks)
	}

	// Provenance is mandatory on every record, and on speaker records most of
	// all: they describe real people and must be able to name their source.
	for _, rec := range store.recordsUnder(t, "records/conferences/") {
		if rec.SourceURL == "" || rec.FetchedAt.IsZero() {
			t.Fatalf("record %s/%s has no provenance: url=%q fetched=%v",
				rec.Dataset, rec.RecordID, rec.SourceURL, rec.FetchedAt)
		}
		if rec.ArtifactKey == "" {
			t.Errorf("record %s/%s names no artifact; a parser fix would not be replayable",
				rec.Dataset, rec.RecordID)
		}
	}
}

// Speakers are keyed on apiId, which is stable across the sessions one person
// appears in — unlike "id", which is per-appearance. Getting this wrong emits
// one single-session row per appearance instead of one row per person.
func TestGastechCrawler_speakerAppearingTwiceIsOneRecordWithTwoSessions(t *testing.T) {
	t.Parallel()

	srv, _ := gastechServer(t, fixture(t, "gastech_agenda.json"))
	c := gastechCrawler(t, srv)
	store := newMemStore()
	env := testDeps(t, store)
	runToCompletion(t, c, env.Deps, core.Job{Source: conferences.GastechName, Kind: core.KindDiscover}, 20)

	speakers := map[string]conferences.SpeakerRecord{}
	for _, rec := range store.recordsUnder(t, "records/conferences/speaker/") {
		var s conferences.SpeakerRecord
		remarshal(t, rec.Payload, &s)
		if _, dup := speakers[s.SpeakerID]; dup {
			t.Fatalf("speaker %s (%s) emitted twice; the dataset is one row per person per event",
				s.SpeakerID, s.Name)
		}
		speakers[s.SpeakerID] = s
	}

	// apiId 38418 (Alessandra Pasini) appears in two of the five captured
	// sessions under two different per-appearance ids.
	multi, ok := speakers["38418"]
	if !ok {
		t.Fatalf("speaker apiId 38418 missing; got %v", slices.Sorted(maps2keys(speakers)))
	}
	if multi.SessionCount != 2 || len(multi.Sessions) != 2 {
		t.Errorf("speaker 38418 has %d session(s), want 2 — keying on the per-appearance id "+
			"instead of apiId would give 1 each across two records", multi.SessionCount)
	}
	if !slices.IsSortedFunc(multi.Sessions, func(a, b conferences.SpeakerAppearance) int {
		return a.StartsAt.Compare(b.StartsAt)
	}) {
		t.Errorf("appearances are not ordered by start time; map iteration order would "+
			"change the content hash between runs: %+v", multi.Sessions)
	}

	// A moderator flag is per-appearance, not per-person.
	mod, ok := speakers["60300"]
	if !ok {
		t.Fatal("speaker apiId 60300 missing")
	}
	if !mod.Moderator || len(mod.Sessions) == 0 || !mod.Sessions[0].Moderator {
		t.Errorf("speaker 60300 should moderate its session: %+v", mod)
	}
}

// The contact fields are on the wire and are always null. They must not reach a
// record: an always-null column implies a contactability the source does not
// offer.
func TestGastechCrawler_noContactFieldsReachTheSpeakerRecord(t *testing.T) {
	t.Parallel()

	srv, _ := gastechServer(t, fixture(t, "gastech_agenda.json"))
	c := gastechCrawler(t, srv)
	store := newMemStore()
	env := testDeps(t, store)
	runToCompletion(t, c, env.Deps, core.Job{Source: conferences.GastechName, Kind: core.KindDiscover}, 20)

	forbidden := []string{"email", "phone", "mobile", "fax", "po_box", "poBox",
		"street", "city", "state", "post_code", "postCode", "company_address"}
	for _, rec := range store.recordsUnder(t, "records/conferences/speaker/") {
		m, ok := rec.Payload.(map[string]any)
		if !ok {
			t.Fatalf("speaker payload is %T, want an object", rec.Payload)
		}
		for _, k := range forbidden {
			if _, present := m[k]; present {
				t.Errorf("speaker record carries a contact field %q; these were null in 100%% of "+
					"1,647 rows and are deliberately not emitted", k)
			}
		}
	}
}

// ObservedAt must be the publisher's own timestamp, never the fetch time.
func TestGastechCrawler_observedAtComesFromTheSourceNotTheClock(t *testing.T) {
	t.Parallel()

	srv, _ := gastechServer(t, fixture(t, "gastech_agenda.json"))
	c := gastechCrawler(t, srv)
	store := newMemStore()
	env := testDeps(t, store)
	runToCompletion(t, c, env.Deps, core.Job{Source: conferences.GastechName, Kind: core.KindDiscover}, 20)

	sessions := store.recordsUnder(t, "records/conferences/session/")
	if len(sessions) == 0 {
		t.Fatal("no session records")
	}
	for _, rec := range sessions {
		if rec.ObservedAt.IsZero() {
			t.Errorf("session %s has a zero ObservedAt but the fixture carries updatedAt on every session", rec.RecordID)
		}
		if rec.ObservedAt.Equal(rec.FetchedAt) {
			t.Errorf("session %s: ObservedAt == FetchedAt (%v); ObservedAt must be the source's own "+
				"updatedAt, not when we fetched", rec.RecordID, rec.ObservedAt)
		}
		if rec.ObservedAt.After(rec.FetchedAt) {
			t.Errorf("session %s: ObservedAt %v is after FetchedAt %v", rec.RecordID, rec.ObservedAt, rec.FetchedAt)
		}
		var s conferences.SessionRecord
		remarshal(t, rec.Payload, &s)
		if !s.UpdatedAt.Equal(rec.ObservedAt) {
			t.Errorf("session %s: payload UpdatedAt %v != envelope ObservedAt %v", s.SessionID, s.UpdatedAt, rec.ObservedAt)
		}
		if s.TimeBasis != conferences.TimeBasisLocalWallClock {
			t.Errorf("session %s: TimeBasis = %q; the API publishes zone-less wall clock and no venue timezone",
				s.SessionID, s.TimeBasis)
		}
	}
}

// TopicSignals is derived data and says so on every row.
func TestGastechCrawler_topicSignalsAreDerivedAndLabelled(t *testing.T) {
	t.Parallel()

	srv, _ := gastechServer(t, fixture(t, "gastech_agenda.json"))
	c := gastechCrawler(t, srv)
	store := newMemStore()
	env := testDeps(t, store)
	runToCompletion(t, c, env.Deps, core.Job{Source: conferences.GastechName, Kind: core.KindDiscover}, 20)

	var withDataCentre int
	for _, rec := range store.recordsUnder(t, "records/conferences/session/") {
		var s conferences.SessionRecord
		remarshal(t, rec.Payload, &s)
		if !s.TopicSignals.Derived {
			t.Errorf("session %s: TopicSignals.Derived = false; the flag exists so a reader cannot "+
				"mistake a keyword match for published data", s.SessionID)
		}
		if s.TopicSignals.RuleSet != conferences.TopicRuleSet {
			t.Errorf("session %s: RuleSet = %q, want %q", s.SessionID, s.TopicSignals.RuleSet, conferences.TopicRuleSet)
		}
		if slices.Contains(s.TopicSignals.Matched, conferences.TopicDataCentre) {
			withDataCentre++
		}
	}
	if withDataCentre == 0 {
		t.Error("no captured session raised the data_centre signal, but the fixture includes " +
			"\"Decarbonising power, LNG & data centres\"")
	}
}

// Re-parsing the same artifact must produce identical keys and identical bytes.
// Anything derived from a counter, a UUID or the clock would break this, and
// would turn a redelivered SQS message into a silent duplicate.
func TestGastechCrawler_reparseIsIdempotentAndClockIndependent(t *testing.T) {
	t.Parallel()

	srv, _ := gastechServer(t, fixture(t, "gastech_agenda.json"))
	c := gastechCrawler(t, srv)
	store := newMemStore()
	env := testDeps(t, store)

	results := runToCompletion(t, c, env.Deps,
		core.Job{Source: conferences.GastechName, Kind: core.KindDiscover}, 20)
	first := store.snapshot(t, "records/")
	if len(first) == 0 {
		t.Fatal("no record parts were written")
	}

	// The parse job as the fetch enqueued it. Re-running exactly this is what
	// at-least-once delivery does.
	var parseJob core.Job
	for _, r := range results {
		for _, j := range r.NextJobs {
			if j.Kind == core.KindParse {
				parseJob = j
			}
		}
	}
	if parseJob.Kind != core.KindParse {
		t.Fatal("no parse job was enqueued")
	}

	// A redelivery happens later in wall-clock terms. Nothing about the output
	// may depend on that: the partition comes from the artifact's fetch time,
	// carried in the job params, never from the clock.
	env.Clock.Advance(72 * time.Hour)
	if _, err := c.Handle(context.Background(), parseJob, env.Deps); err != nil {
		t.Fatalf("replayed parse: %v", err)
	}

	second := store.snapshot(t, "records/")
	if len(second) != len(first) {
		t.Fatalf("replay changed the part count: %d then %d\n first: %v\nsecond: %v",
			len(first), len(second), slices.Sorted(maps2keys(first)), slices.Sorted(maps2keys(second)))
	}
	for k, want := range first {
		got, ok := second[k]
		if !ok {
			t.Errorf("replay orphaned part %s and wrote a new key; every record in it would be double-counted", k)
			continue
		}
		if !bytes.Equal(got, want) {
			t.Errorf("replay changed the bytes of %s; a re-parse of an unchanged artifact must be a no-op", k)
		}
	}
}

// The collision test. Two events parse into the same dt= partition, and without
// a Discriminator derived from the artifact key the second silently destroys
// the first. This asserts on the OBJECT STORE, never on the returned Result:
// both jobs report success either way.
func TestGastechCrawler_twoEventsInOnePartitionBothSurvive(t *testing.T) {
	t.Parallel()

	srv, _ := gastechServer(t, fixture(t, "gastech_agenda.json"))
	c := gastechCrawler(t, srv,
		conferences.GastechEvent{Slug: "gastech-2026"},
		conferences.GastechEvent{Slug: "egypes-2026"},
	)
	store := newMemStore()
	env := testDeps(t, store)

	runToCompletion(t, c, env.Deps, core.Job{Source: conferences.GastechName, Kind: core.KindDiscover}, 30)

	// Both events share one artifact body in this test, so the artifact keys are
	// distinguished by the filename (the slug), which is what the discriminator
	// hashes.
	for _, ds := range []string{conferences.DatasetEvent, conferences.DatasetSession, conferences.DatasetSpeaker} {
		prefix := "records/conferences/" + ds + "/"
		keys := store.keysUnder(t, prefix)
		if len(keys) != 2 {
			t.Errorf("%s holds %d part(s) %v, want 2 — one writer overwrote the other", ds, len(keys), keys)
		}
	}
	// Two events, five sessions each: 10 sessions must survive, not 5.
	if got := len(store.recordsUnder(t, "records/conferences/session/")); got != 10 {
		t.Errorf("%d session records survived, want 10 (5 per event × 2 events)", got)
	}
	if got := len(store.recordsUnder(t, "records/conferences/event/")); got != 2 {
		t.Errorf("%d event records survived, want 2", got)
	}
}

// A parse that cannot name its artifact must refuse rather than fall back to
// the undiscriminated part-NNNN layout, which is where records are lost.
func TestParseAgenda_emptyArtifactKeyIsRefused(t *testing.T) {
	t.Parallel()

	_, err := conferences.ParseAgenda(context.Background(), fixture(t, "gastech_agenda.json"),
		conferences.AgendaParseOptions{
			Store:     newMemStore(),
			Event:     conferences.GastechEvent{Slug: "gastech-2026"},
			SourceURL: "https://example.invalid/agenda",
			FetchedAt: testTime,
		})
	if !errors.Is(err, conferences.ErrNoArtifactKey) {
		t.Fatalf("err = %v, want ErrNoArtifactKey", err)
	}
}

func TestGastechCrawler_fetchErrors(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		body   string
		status int
		params map[string]string
		errHas string
		noop   bool
	}{
		{
			name: "an unknown slug answered with 200 and an object is refused by shape",
			body: `{"error":"unknown"}`, status: 200,
			params: map[string]string{conferences.ParamEvent: "gastech-2026"},
			errHas: "not a top-level JSON array",
		},
		{
			name: "an empty programme is a no-op, not a failure",
			body: `[]`, status: 200,
			params: map[string]string{conferences.ParamEvent: "gastech-2026"},
			noop:   true,
		},
		{
			name: "a fetch job with no event param is a wiring error",
			body: `[]`, status: 200, params: map[string]string{},
			errHas: conferences.ParamEvent,
		},
		{
			name: "a 500 surfaces", body: "boom", status: 500,
			params: map[string]string{conferences.ParamEvent: "gastech-2026"},
			errHas: "fetch",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tt.status)
				_, _ = w.Write([]byte(tt.body))
			}))
			defer srv.Close()

			c := gastechCrawler(t, srv)
			env := testDeps(t, nil)
			res, err := c.Handle(context.Background(),
				core.Job{Source: conferences.GastechName, Kind: core.KindFetch, Params: tt.params}, env.Deps)

			if tt.noop {
				if err != nil {
					t.Fatalf("an empty programme must be a no-op: %v", err)
				}
				if !res.NotModified || len(res.NextJobs) != 0 {
					t.Errorf("result = %+v, want NotModified with no follow-on work", res)
				}
				return
			}
			if err == nil {
				t.Fatalf("err = nil, want one mentioning %q", tt.errHas)
			}
			if !strings.Contains(err.Error(), tt.errHas) {
				t.Errorf("err = %v, want it to mention %q", err, tt.errHas)
			}
		})
	}
}

func TestGastechCrawler_unsupportedJobKind(t *testing.T) {
	t.Parallel()

	srv, _ := gastechServer(t, fixture(t, "gastech_agenda.json"))
	c := gastechCrawler(t, srv)
	env := testDeps(t, nil)
	_, err := c.Handle(context.Background(), core.Job{Source: conferences.GastechName, Kind: "sideways"}, env.Deps)
	if err == nil || !strings.Contains(err.Error(), "sideways") {
		t.Fatalf("err = %v, want it to name the unsupported kind", err)
	}
}

// maps2keys is a tiny helper; slices.Sorted needs an iterator.
func maps2keys[K comparable, V any](m map[K]V) func(func(K) bool) {
	return func(yield func(K) bool) {
		for k := range m {
			if !yield(k) {
				return
			}
		}
	}
}
