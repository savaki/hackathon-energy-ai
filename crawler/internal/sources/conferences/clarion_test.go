package conferences_test

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/matt/energy-crawler/internal/core"
	"github.com/matt/energy-crawler/internal/parse/jsonld"
	"github.com/matt/energy-crawler/internal/sources/conferences"
)

// clarionSite builds a one-site config pointed at a test server.
func clarionSite(srv *httptest.Server) conferences.ClarionSite {
	return conferences.ClarionSite{
		Slug: "powergen", Name: "POWERGEN International",
		SitemapURL: srv.URL + "/sitemap.xml",
		Organiser:  "Clarion Events", Country: "United States",
	}
}

// clarionServer serves a fixture-backed site: a sitemap index, one child
// sitemap, and the speaker and session pages the child names. It records every
// path requested so a test can prove discovery was sitemap-driven rather than
// a crawl.
func clarionServer(t *testing.T) (*httptest.Server, *[]string) {
	t.Helper()
	var asked []string
	mux := http.NewServeMux()
	srv := httptest.NewUnstartedServer(nil)

	index := func() string {
		return `<?xml version="1.0" encoding="UTF-8"?><sitemapindex xmlns="http://www.sitemaps.org/schemas/sitemap/0.9">` +
			`<sitemap><loc>` + srv.URL + `/__media/sitemap_pages.xml</loc></sitemap>` +
			`<sitemap><loc>` + srv.URL + `/__media/sitemap_speakers.xml</loc></sitemap>` +
			`<sitemap><loc>` + srv.URL + `/__media/sitemap_2026-conference-sessions.xml</loc></sitemap>` +
			`</sitemapindex>`
	}
	speakers := func() string {
		return `<?xml version="1.0" encoding="UTF-8"?><urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9">` +
			`<url><loc>` + srv.URL + `/speakers</loc><lastmod>2026-05-20T14:20:20Z</lastmod></url>` +
			`<url><loc>` + srv.URL + `/speakers/aimee-mills</loc><lastmod>2026-04-24T09:13:44Z</lastmod></url>` +
			`<url><loc>` + srv.URL + `/speakers/amandeep-gupta</loc><lastmod>2026-04-25T09:13:44Z</lastmod></url>` +
			`</urlset>`
	}
	sessions := func() string {
		return `<?xml version="1.0" encoding="UTF-8"?><urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9">` +
			`<url><loc>` + srv.URL + `/2026-conference-sessions/btm</loc><lastmod>2026-04-26T09:13:44Z</lastmod></url>` +
			`</urlset>`
	}

	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		asked = append(asked, r.URL.Path)
		switch r.URL.Path {
		case "/sitemap.xml":
			w.Header().Set("Content-Type", "application/xml")
			_, _ = w.Write([]byte(index()))
		case "/__media/sitemap_speakers.xml":
			w.Header().Set("Content-Type", "application/xml")
			_, _ = w.Write([]byte(speakers()))
		case "/__media/sitemap_2026-conference-sessions.xml":
			w.Header().Set("Content-Type", "application/xml")
			_, _ = w.Write([]byte(sessions()))
		case "/__media/sitemap_pages.xml":
			t.Errorf("the pages sitemap was fetched; it matches no configured pattern and must be skipped")
			w.WriteHeader(http.StatusNotFound)
		case "/speakers":
			_, _ = w.Write(fixture(t, "clarion_no_jsonld.html"))
		case "/speakers/aimee-mills":
			_, _ = w.Write(fixture(t, "clarion_speaker_sameas.html"))
		case "/speakers/amandeep-gupta":
			_, _ = w.Write(fixture(t, "clarion_speaker_no_sameas.html"))
		case "/2026-conference-sessions/btm":
			_, _ = w.Write(fixture(t, "clarion_session.html"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
	srv.Config = &http.Server{Handler: mux}
	srv.Start()
	t.Cleanup(srv.Close)
	return srv, &asked
}

func TestClarionCrawler_contract(t *testing.T) {
	t.Parallel()

	c := conferences.NewClarion(conferences.ClarionConfig{})
	if c.Name() != conferences.ClarionName {
		t.Errorf("Name() = %q, want %q", c.Name(), conferences.ClarionName)
	}
	if c.RobotsRestricted() {
		t.Error("RobotsRestricted() = true; all four sites permit the speaker and agenda paths")
	}
	if len(c.Seeds()) == 0 {
		t.Error("Seeds() is empty")
	}
	for _, s := range c.Config().Sites {
		if s.Slug == "" || s.SitemapURL == "" {
			t.Errorf("site %+v is missing a slug or sitemap URL", s)
		}
		if !strings.HasPrefix(s.SitemapURL, "https://") {
			t.Errorf("site %s sitemap URL %q is not https", s.Slug, s.SitemapURL)
		}
	}
}

// The headline behaviour: sitemap-driven discovery, then one record per page.
func TestClarionCrawler_sitemapDrivenDiscoveryToRecords(t *testing.T) {
	t.Parallel()

	srv, asked := clarionServer(t)
	c := conferences.NewClarion(conferences.ClarionConfig{Sites: []conferences.ClarionSite{clarionSite(srv)}})
	store := newMemStore()
	env := testDeps(t, store)

	runToCompletion(t, c, env.Deps, core.Job{Source: conferences.ClarionName, Kind: core.KindDiscover}, 40)

	// Only the selected child sitemaps and their URLs were fetched. Nothing
	// else on the host was touched — that is the point of using the sitemap.
	want := []string{
		"/sitemap.xml",
		"/__media/sitemap_speakers.xml",
		"/__media/sitemap_2026-conference-sessions.xml",
		"/speakers",
		"/speakers/aimee-mills",
		"/speakers/amandeep-gupta",
		"/2026-conference-sessions/btm",
	}
	got := slices.Clone(*asked)
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("fetched paths = %v, want %v", got, want)
	}

	speakers := store.recordsUnder(t, "records/conferences/speaker/")
	if len(speakers) != 2 {
		t.Fatalf("speaker records = %d, want 2 (the section index page carries no JSON-LD)", len(speakers))
	}
	sessions := store.recordsUnder(t, "records/conferences/session/")
	if len(sessions) != 1 {
		t.Fatalf("session records = %d, want 1", len(sessions))
	}
	events := store.recordsUnder(t, "records/conferences/event/")
	if len(events) != 1 {
		t.Fatalf("event records = %d, want 1", len(events))
	}

	// ObservedAt is the sitemap's <lastmod>, which is the publisher's own
	// timestamp — that is what the sitemap is worth beyond the URL list.
	byName := map[string]core.Envelope{}
	for _, rec := range speakers {
		var s conferences.SpeakerRecord
		remarshal(t, rec.Payload, &s)
		byName[s.Name] = rec
		if rec.SourceURL == "" || rec.FetchedAt.IsZero() {
			t.Errorf("speaker %s has no provenance", s.Name)
		}
	}
	if got, want := byName["Aimee Mills"].ObservedAt, time.Date(2026, 4, 24, 9, 13, 44, 0, time.UTC); !got.Equal(want) {
		t.Errorf("ObservedAt = %v, want the sitemap lastmod %v", got, want)
	}
	if got, want := byName["Amandeep Gupta"].ObservedAt, time.Date(2026, 4, 25, 9, 13, 44, 0, time.UTC); !got.Equal(want) {
		t.Errorf("ObservedAt = %v, want the sitemap lastmod %v", got, want)
	}
}

// sameAs is present on roughly 38% of speakers. Both branches must be right,
// and the absent branch must not invent a URL.
func TestClarionCrawler_linkedInFromSameAsAndItsAbsence(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		fixture  string
		wantName string
		wantLink string
		wantCo   string
	}{
		{
			name: "sameAs carries a LinkedIn profile", fixture: "clarion_speaker_sameas.html",
			wantName: "Aimee Mills",
			// The captured value contains a literal %20 that does not resolve.
			wantLink: "https://www.linkedin.com/in/aimee-mills-368b3826",
			wantCo:   "EPRI",
		},
		{
			name: "no sameAs key at all", fixture: "clarion_speaker_no_sameas.html",
			wantName: "Amandeep Gupta", wantLink: "", wantCo: "Fluence Energy",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			page, err := conferences.ParseClarionPage(fixture(t, tt.fixture), conferences.ClarionPageOptions{
				Site:    conferences.ClarionSite{Slug: "powergen"},
				PageURL: "https://www.powergen.com/speakers/" + tt.wantName,
				LastMod: testTime,
			})
			if err != nil {
				t.Fatalf("ParseClarionPage: %v", err)
			}
			if len(page.Speakers) != 1 {
				t.Fatalf("speakers = %d, want 1", len(page.Speakers))
			}
			s := page.Speakers[0]
			if s.Name != tt.wantName {
				t.Errorf("Name = %q, want %q", s.Name, tt.wantName)
			}
			if s.LinkedInURL != tt.wantLink {
				t.Errorf("LinkedInURL = %q, want %q", s.LinkedInURL, tt.wantLink)
			}
			if s.Company != tt.wantCo {
				t.Errorf("Company = %q, want %q (it comes from worksFor.name)", s.Company, tt.wantCo)
			}
			if s.JobTitle == "" {
				t.Error("JobTitle is empty")
			}
			if s.Bio == "" {
				t.Error("Bio is empty")
			}
			if strings.Contains(s.Bio, "<p>") {
				t.Errorf("Bio still carries markup: %q", s.Bio)
			}
			if s.AvatarURL == "" {
				t.Error("AvatarURL is empty; the pages publish an image")
			}
			if len(page.Sessions) != 0 {
				t.Errorf("a speaker page produced %d session(s)", len(page.Sessions))
			}
		})
	}
}

// Session pages publish "performer": [] on every page observed, so the session
// side carries no speaker link at all. Emitting zero rather than inventing one
// is what keeps SpeakerCount == 0 meaningful.
func TestClarionCrawler_sessionPagePublishesNoPerformers(t *testing.T) {
	t.Parallel()

	page, err := conferences.ParseClarionPage(fixture(t, "clarion_session.html"), conferences.ClarionPageOptions{
		Site:    conferences.ClarionSite{Slug: "powergen"},
		PageURL: "https://www.powergen.com/2026-conference-sessions/btm",
		LastMod: testTime,
	})
	if err != nil {
		t.Fatalf("ParseClarionPage: %v", err)
	}
	if len(page.Sessions) != 1 {
		t.Fatalf("sessions = %d, want 1", len(page.Sessions))
	}
	s := page.Sessions[0]
	if s.SpeakerCount != 0 || len(s.SpeakerIDs) != 0 {
		t.Errorf("SpeakerIDs = %v; every session page observed publishes an empty performer array, "+
			"so the join must run from the speaker side", s.SpeakerIDs)
	}
	if s.SessionType != "EducationEvent" {
		t.Errorf("SessionType = %q, want EducationEvent — an exact \"Event\" match would miss these pages", s.SessionType)
	}
	if s.TimeBasis != conferences.TimeBasisUTC {
		t.Errorf("TimeBasis = %q, want %q; these dates carry an explicit Z", s.TimeBasis, conferences.TimeBasisUTC)
	}
	want := time.Date(2026, 1, 20, 15, 15, 0, 0, time.UTC)
	if !s.StartsAt.Equal(want) {
		t.Errorf("StartsAt = %v, want %v", s.StartsAt, want)
	}
	if s.Room != "Data Center Zone - Exhibit Hall Booth 655" {
		t.Errorf("Room = %q, want the location.name", s.Room)
	}
	if !slices.Contains(s.TopicSignals.Matched, conferences.TopicDataCentre) {
		t.Errorf("TopicSignals = %v, want data_centre for a title about data centre power", s.TopicSignals.Matched)
	}
}

func TestParseClarionPage_pagesWithoutUsableStructuredData(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		body    string
		fixture string
		wantErr error
	}{
		{
			name: "a listing page with no JSON-LD at all", fixture: "clarion_no_jsonld.html",
			wantErr: jsonld.ErrNoBlocks,
		},
		{
			name: "JSON-LD present but no Person or Event is a regression, not a no-op",
			body: `<html><head><script type="application/ld+json">` +
				`{"@context":"https://schema.org","@type":"BreadcrumbList","itemListElement":[]}` +
				`</script></head><body></body></html>`,
			wantErr: conferences.ErrNoRecognisedJSONLD,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			body := []byte(tt.body)
			if tt.fixture != "" {
				body = fixture(t, tt.fixture)
			}
			_, err := conferences.ParseClarionPage(body, conferences.ClarionPageOptions{
				Site: conferences.ClarionSite{Slug: "powergen"}, PageURL: "https://x.example/p",
			})
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("err = %v, want %v", err, tt.wantErr)
			}
		})
	}
}

// A page with no structured data is expected — the sitemaps list section index
// pages too — and must be a no-op, not a failed job that dead-letters.
func TestClarionCrawler_pageWithoutJSONLDIsANoOpNotAFailure(t *testing.T) {
	t.Parallel()

	srv, _ := clarionServer(t)
	c := conferences.NewClarion(conferences.ClarionConfig{Sites: []conferences.ClarionSite{clarionSite(srv)}})
	store := newMemStore()
	env := testDeps(t, store)

	fetchRes, err := c.Handle(context.Background(), core.Job{
		Source: conferences.ClarionName, Kind: core.KindFetch,
		Params: map[string]string{
			conferences.ParamEvent: "powergen",
			conferences.ParamURL:   srv.URL + "/speakers",
			conferences.ParamDoc:   string(conferences.DocPage),
		},
	}, env.Deps)
	if err != nil {
		t.Fatalf("fetch: %v", err)
	}
	res, err := c.Handle(context.Background(), fetchRes.NextJobs[0], env.Deps)
	if err != nil {
		t.Fatalf("a page with no JSON-LD must be a no-op: %v", err)
	}
	if res.RecordCount != 0 {
		t.Errorf("RecordCount = %d, want 0", res.RecordCount)
	}
}

// A sitemap must not be able to send this crawler at another host. That would
// turn it into an open redirect using our user-agent and politeness budget.
func TestClarionCrawler_refusesOffSiteURLs(t *testing.T) {
	t.Parallel()

	srv, _ := clarionServer(t)
	c := conferences.NewClarion(conferences.ClarionConfig{Sites: []conferences.ClarionSite{clarionSite(srv)}})
	env := testDeps(t, nil)
	env.Deps.HTTP = forbiddenHTTP{t}

	for _, target := range []string{
		"https://evil.example/speakers/x",
		"file:///etc/passwd",
		"http://127.0.0.1:1/admin",
	} {
		_, err := c.Handle(context.Background(), core.Job{
			Source: conferences.ClarionName, Kind: core.KindFetch,
			Params: map[string]string{
				conferences.ParamEvent: "powergen",
				conferences.ParamURL:   target,
				conferences.ParamDoc:   string(conferences.DocPage),
			},
		}, env.Deps)
		if err == nil {
			t.Errorf("fetching %q succeeded; a sitemap must not be able to redirect the crawler off-site", target)
		}
	}
}

// Two speaker pages parse into one dt= partition. Without a Discriminator
// derived from the artifact key the second silently destroys the first.
// Asserted on the object store, never on the returned Result.
func TestClarionCrawler_twoPagesInOnePartitionBothSurvive(t *testing.T) {
	t.Parallel()

	srv, _ := clarionServer(t)
	c := conferences.NewClarion(conferences.ClarionConfig{Sites: []conferences.ClarionSite{clarionSite(srv)}})
	store := newMemStore()
	env := testDeps(t, store)

	for _, path := range []string{"/speakers/aimee-mills", "/speakers/amandeep-gupta"} {
		fetchRes, err := c.Handle(context.Background(), core.Job{
			Source: conferences.ClarionName, Kind: core.KindFetch,
			Params: map[string]string{
				conferences.ParamEvent: "powergen",
				conferences.ParamURL:   srv.URL + path,
				conferences.ParamDoc:   string(conferences.DocPage),
			},
		}, env.Deps)
		if err != nil {
			t.Fatalf("fetch %s: %v", path, err)
		}
		if _, err := c.Handle(context.Background(), fetchRes.NextJobs[0], env.Deps); err != nil {
			t.Fatalf("parse %s: %v", path, err)
		}
	}

	keys := store.keysUnder(t, "records/conferences/speaker/")
	if len(keys) != 2 {
		t.Errorf("speaker partition holds %d part(s) %v, want 2 — one writer overwrote the other", len(keys), keys)
	}
	if got := len(store.recordsUnder(t, "records/conferences/speaker/")); got != 2 {
		t.Errorf("%d speaker records survived, want 2", got)
	}
	for _, k := range keys {
		if !strings.Contains(k, "/part-") || strings.HasSuffix(k, "/part-0000.jsonl.gz") {
			t.Errorf("part key %q is undiscriminated; two writers in one partition would collide", k)
		}
	}
}

func TestClarionCrawler_sitemapPatternSelection(t *testing.T) {
	t.Parallel()

	srv, _ := clarionServer(t)
	tests := []struct {
		name     string
		patterns []string
		want     int
	}{
		{name: "defaults select speakers and sessions", patterns: nil, want: 2},
		{name: "a narrower pattern selects fewer", patterns: []string{"speaker"}, want: 1},
		{name: "an empty non-nil slice selects everything", patterns: []string{}, want: 3},
		{name: "a pattern matching nothing selects nothing", patterns: []string{"zzz"}, want: 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			c := conferences.NewClarion(conferences.ClarionConfig{
				Sites:           []conferences.ClarionSite{clarionSite(srv)},
				SitemapPatterns: tt.patterns,
			})
			store := newMemStore()
			env := testDeps(t, store)
			fetchRes, err := c.Handle(context.Background(), core.Job{
				Source: conferences.ClarionName, Kind: core.KindFetch,
				Params: map[string]string{
					conferences.ParamEvent: "powergen",
					conferences.ParamURL:   srv.URL + "/sitemap.xml",
					conferences.ParamDoc:   string(conferences.DocSitemapIndex),
				},
			}, env.Deps)
			if err != nil {
				t.Fatalf("fetch: %v", err)
			}
			res, err := c.Handle(context.Background(), fetchRes.NextJobs[0], env.Deps)
			if err != nil {
				t.Fatalf("parse index: %v", err)
			}
			if len(res.NextJobs) != tt.want {
				var locs []string
				for _, j := range res.NextJobs {
					locs = append(locs, j.Params[conferences.ParamURL])
				}
				t.Errorf("selected %d child sitemap(s) %v, want %d", len(res.NextJobs), locs, tt.want)
			}
		})
	}
}

func TestClarionCrawler_errors(t *testing.T) {
	t.Parallel()

	srv, _ := clarionServer(t)
	c := conferences.NewClarion(conferences.ClarionConfig{Sites: []conferences.ClarionSite{clarionSite(srv)}})
	env := testDeps(t, nil)

	tests := []struct {
		name   string
		job    core.Job
		errHas string
	}{
		{
			name:   "a fetch with no URL is a wiring error",
			job:    core.Job{Kind: core.KindFetch, Params: map[string]string{conferences.ParamEvent: "powergen"}},
			errHas: conferences.ParamURL,
		},
		{
			name: "a fetch for an unconfigured site is refused",
			job: core.Job{Kind: core.KindFetch, Params: map[string]string{
				conferences.ParamEvent: "nope", conferences.ParamURL: srv.URL + "/x"}},
			errHas: "not configured",
		},
		{
			name:   "a parse with no artifact key is a wiring error",
			job:    core.Job{Kind: core.KindParse, Params: map[string]string{conferences.ParamEvent: "powergen"}},
			errHas: conferences.ParamArtifactKey,
		},
		{
			name:   "a discover naming an unconfigured site is refused",
			job:    core.Job{Kind: core.KindDiscover, Params: map[string]string{conferences.ParamEvent: "nope"}},
			errHas: "not configured",
		},
		{name: "an unsupported job kind is refused", job: core.Job{Kind: "sideways"}, errHas: "sideways"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			job := tt.job
			job.Source = conferences.ClarionName
			_, err := c.Handle(context.Background(), job, env.Deps)
			if err == nil || !strings.Contains(err.Error(), tt.errHas) {
				t.Fatalf("err = %v, want it to mention %q", err, tt.errHas)
			}
		})
	}
}

// A sitemap URL that starts serving an HTML error page must fail loudly rather
// than decode to zero entries and look like a site with no speakers.
func TestClarionCrawler_indexServingTheWrongDocumentFailsLoudly(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`<?xml version="1.0"?><urlset><url><loc>https://x.example/a</loc></url></urlset>`))
	}))
	defer srv.Close()

	c := conferences.NewClarion(conferences.ClarionConfig{Sites: []conferences.ClarionSite{clarionSite(srv)}})
	env := testDeps(t, nil)

	fetchRes, err := c.Handle(context.Background(), core.Job{
		Source: conferences.ClarionName, Kind: core.KindFetch,
		Params: map[string]string{
			conferences.ParamEvent: "powergen",
			conferences.ParamURL:   srv.URL + "/sitemap.xml",
			conferences.ParamDoc:   string(conferences.DocSitemapIndex),
		},
	}, env.Deps)
	if err != nil {
		t.Fatalf("fetch: %v", err)
	}
	if _, err := c.Handle(context.Background(), fetchRes.NextJobs[0], env.Deps); err == nil {
		t.Fatal("a urlset served where an index was expected parsed without error")
	}
}

// A re-parse of the same stored page must produce identical keys and identical
// bytes, however much later it happens. The Gastech path has the same guard;
// this is the Clarion half, and it is what makes an at-least-once redelivery an
// overwrite rather than a duplicate.
func TestClarionCrawler_reparseIsIdempotentAndClockIndependent(t *testing.T) {
	t.Parallel()

	srv, _ := clarionServer(t)
	c := conferences.NewClarion(conferences.ClarionConfig{Sites: []conferences.ClarionSite{clarionSite(srv)}})
	store := newMemStore()
	env := testDeps(t, store)

	fetchRes, err := c.Handle(context.Background(), core.Job{
		Source: conferences.ClarionName, Kind: core.KindFetch,
		Params: map[string]string{
			conferences.ParamEvent:   "powergen",
			conferences.ParamURL:     srv.URL + "/speakers/aimee-mills",
			conferences.ParamDoc:     string(conferences.DocPage),
			conferences.ParamLastMod: "2026-04-24T09:13:44Z",
		},
	}, env.Deps)
	if err != nil {
		t.Fatalf("fetch: %v", err)
	}
	parseJob := fetchRes.NextJobs[0]
	if _, err := c.Handle(context.Background(), parseJob, env.Deps); err != nil {
		t.Fatalf("parse: %v", err)
	}
	first := store.snapshot(t, "records/")
	if len(first) == 0 {
		t.Fatal("no record parts were written")
	}

	env.Clock.Advance(72 * time.Hour)
	if _, err := c.Handle(context.Background(), parseJob, env.Deps); err != nil {
		t.Fatalf("replayed parse: %v", err)
	}

	second := store.snapshot(t, "records/")
	if len(second) != len(first) {
		t.Fatalf("replay changed the part count: %d then %d", len(first), len(second))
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

// Every session page observed publishes an empty performer array, so the
// non-empty branch has no fixture and would otherwise be untested — which is
// exactly the shape of a field that silently becomes wrong the day the
// publisher starts using it.
//
// The identifier must be derived from the performer's URL, the same way a
// speaker page's is. A name cannot join to a page-path speaker id, so filling
// SpeakerIDs with names would look like a working link and be one.
func TestClarionCrawler_sessionWithPerformersKeysThemTheSameWayTheSpeakerPageDoes(t *testing.T) {
	t.Parallel()

	const page = `<html><head><script type="application/ld+json">
{"@context":"https://schema.org","@type":"EducationEvent",
 "name":"Behind-the-meter gas for data centres",
 "startDate":"2026-01-20T15:15:00Z","endDate":"2026-01-20T16:00:00Z",
 "location":{"@type":"Place","name":"301A"},
 "performer":[
   {"@type":"Person","name":"Aimee Mills","url":"https://www.powergen.com/speakers/aimee-mills"},
   {"@type":"Person","name":"Amandeep Gupta","url":"https://www.powergen.com/speakers/amandeep-gupta"},
   {"@type":"Person","name":"Nameless Person"}
 ]}
</script></head><body></body></html>`

	got, err := conferences.ParseClarionPage([]byte(page), conferences.ClarionPageOptions{
		Site:    conferences.ClarionSite{Slug: "powergen"},
		PageURL: "https://www.powergen.com/2026-conference-sessions/btm-for-data-centres",
		LastMod: testTime,
	})
	if err != nil {
		t.Fatalf("ParseClarionPage: %v", err)
	}
	if len(got.Sessions) != 1 {
		t.Fatalf("sessions = %d, want 1", len(got.Sessions))
	}
	s := got.Sessions[0]

	// These are the exact values speakerFromJSONLD produces for the same two
	// speaker pages, so the two sides genuinely join.
	want := []string{"speakers/aimee-mills", "speakers/amandeep-gupta"}
	if !slices.Equal(s.SpeakerIDs, want) {
		t.Errorf("SpeakerIDs = %v, want %v — a performer's NAME cannot match a page-path speaker id, "+
			"so populating this field with names would look like a working join and be a broken one",
			s.SpeakerIDs, want)
	}
	// The publisher listed three; only two can be keyed. Both facts survive.
	if s.SpeakerCount != 3 {
		t.Errorf("SpeakerCount = %d, want 3 (what the publisher listed)", s.SpeakerCount)
	}
	if got.UnresolvedPerformers != 1 {
		t.Errorf("UnresolvedPerformers = %d, want 1; a performer with no URL must be visible, not dropped",
			got.UnresolvedPerformers)
	}

	// Cross-check against the real speaker fixtures: the ids must be identical
	// on both sides or the join is decorative.
	sp, err := conferences.ParseClarionPage(fixture(t, "clarion_speaker_sameas.html"), conferences.ClarionPageOptions{
		Site:    conferences.ClarionSite{Slug: "powergen"},
		PageURL: "https://www.powergen.com/speakers/aimee-mills",
	})
	if err != nil {
		t.Fatalf("ParseClarionPage(speaker): %v", err)
	}
	if len(sp.Speakers) != 1 || sp.Speakers[0].SpeakerID != want[0] {
		t.Fatalf("speaker page produced id %q, want %q — the two sides do not join",
			sp.Speakers[0].SpeakerID, want[0])
	}
}
