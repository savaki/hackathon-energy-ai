package oempress_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/matt/energy-crawler/internal/core"
	"github.com/matt/energy-crawler/internal/sources/oempress"
)

// gevServer serves a fixture-backed GE Vernova: an RSS feed whose items point
// back at the server, one press-release article, and one press-path URL that
// is not an article. It records every path requested so a test can prove
// discovery was feed-driven.
func gevServer(t *testing.T) (*httptest.Server, *[]string) {
	t.Helper()
	var asked []string
	mux := http.NewServeMux()
	srv := httptest.NewUnstartedServer(nil)

	feed := func() string {
		return `<?xml version="1.0" encoding="utf-8"?>` +
			`<rss xmlns:dc="http://purl.org/dc/elements/1.1/" version="2.0"><channel>` +
			`<title>GE Vernova News</title><link>` + srv.URL + `/news/</link>` +
			`<item><title>Hawaiian Electric orders GE Vernova aeroderivative packages</title>` +
			`<link>` + srv.URL + `/news/press-releases/hawaiian-electric-order</link>` +
			`<pubDate>Mon, 20 Jul 2026 07:50:17
 +0000</pubDate></item>` +
			`<item><title>Not an article</title>` +
			`<link>` + srv.URL + `/news/press-releases/listing</link>` +
			`<pubDate>Sun, 19 Jul 2026 08:00:00 +0000</pubDate></item>` +
			`<item><title>Investor day</title>` +
			`<link>` + srv.URL + `/investors/events/investor-day</link>` +
			`<pubDate>Sat, 18 Jul 2026 08:00:00 +0000</pubDate></item>` +
			`<item><title>Off-site</title>` +
			`<link>https://elsewhere.example.com/news/press-releases/foreign</link>` +
			`<pubDate>Fri, 17 Jul 2026 08:00:00 +0000</pubDate></item>` +
			`</channel></rss>`
	}

	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		asked = append(asked, r.URL.Path)
		switch r.URL.Path {
		case "/news/subscribe/all/rss.xml":
			w.Header().Set("Content-Type", "application/rss+xml")
			_, _ = w.Write([]byte(feed()))
		case "/news/press-releases/hawaiian-electric-order":
			_, _ = w.Write(fixture(t, "gevernova_article.html"))
		case "/news/press-releases/listing":
			_, _ = w.Write([]byte(`<html><body><h1>All press releases</h1></body></html>`))
		case "/investors/events/investor-day":
			t.Errorf("a non-press URL was fetched: %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
	srv.Config = &http.Server{Handler: mux}
	srv.Start()
	t.Cleanup(srv.Close)
	return srv, &asked
}

func TestCrawler_contract(t *testing.T) {
	t.Parallel()

	c := oempress.New(oempress.Config{})
	if c.Name() != oempress.Name {
		t.Errorf("Name() = %q, want %q", c.Name(), oempress.Name)
	}
	if c.RobotsRestricted() {
		t.Error("RobotsRestricted() = true; both publishers permit every path this crawler fetches")
	}
	seeds := c.Seeds()
	if len(seeds) != 1 || seeds[0].Kind != core.KindDiscover || seeds[0].Source != oempress.Name {
		t.Errorf("Seeds() = %+v, want one discover job for %q", seeds, oempress.Name)
	}
	cfg := c.Config()
	if len(cfg.Publishers) != 2 {
		t.Fatalf("default publishers = %d, want 2 (gevernova, siemensenergy)", len(cfg.Publishers))
	}
	slugs := []string{cfg.Publishers[0].Slug(), cfg.Publishers[1].Slug()}
	if !reflect.DeepEqual(slugs, []string{oempress.GEVernovaSlug, oempress.SiemensEnergySlug}) {
		t.Errorf("default slugs = %v", slugs)
	}
	for _, p := range cfg.Publishers {
		if !strings.HasPrefix(p.IndexURL(), "https://") {
			t.Errorf("publisher %s index URL %q is not https", p.Slug(), p.IndexURL())
		}
	}
}

func TestGEVernova_endToEnd(t *testing.T) {
	t.Parallel()

	srv, asked := gevServer(t)
	env := testDeps(t, nil)
	c := oempress.New(oempress.Config{
		Publishers: []oempress.Publisher{oempress.NewGEVernova(srv.URL + "/news/subscribe/all/rss.xml")},
	})

	results := runToCompletion(t, c, env.Deps, c.Seeds()[0], 50)

	// The off-site item must be refused, the investor-events item filtered,
	// so exactly the feed plus two press pages are fetched.
	wantAsked := []string{
		"/news/subscribe/all/rss.xml",
		"/news/press-releases/hawaiian-electric-order",
		"/news/press-releases/listing",
	}
	if !reflect.DeepEqual(*asked, wantAsked) {
		t.Errorf("requests = %v, want %v", *asked, wantAsked)
	}
	if !env.Log.contains("off-site") && !anyNote(results, "off-site refused") {
		t.Error("the off-site feed entry was not visibly refused")
	}

	envs := env.Store.recordsUnder(t, "records/oempress/press_release/")
	if len(envs) != 1 {
		t.Fatalf("got %d press_release records, want 1 (the listing page is not an article)", len(envs))
	}
	e := envs[0]
	if e.Source != oempress.Source || e.Dataset != oempress.DatasetPressRelease {
		t.Errorf("envelope source/dataset = %s/%s", e.Source, e.Dataset)
	}
	if e.ArtifactKey == "" || e.SourceURL == "" || e.FetchedAt.IsZero() {
		t.Errorf("envelope is missing provenance: %+v", e)
	}
	if got, want := e.ObservedAt.UTC().Format("2006-01-02"), "2026-07-21"; got != want {
		// dateModified (2026-07-21) is later than datePublished and wins.
		t.Errorf("ObservedAt = %s, want %s", got, want)
	}

	var rec oempress.PressRelease
	remarshal(t, e.Payload, &rec)
	if rec.Publisher != oempress.GEVernovaSlug {
		t.Errorf("Publisher = %q", rec.Publisher)
	}
	if !strings.HasSuffix(rec.URL, "/news/press-releases/hawaiian-electric-order") {
		t.Errorf("URL = %q", rec.URL)
	}
	if !strings.Contains(rec.Title, "Hawaiian Electric orders") {
		t.Errorf("Title = %q", rec.Title)
	}
	if !strings.Contains(rec.Body, "250 megawatts (MW) of firm power") {
		t.Errorf("Body is missing the order text: %.120q", rec.Body)
	}
	for _, sig := range []string{"contract", "gas_turbine", "order"} {
		if !contains(rec.OrderSignals.Matched, sig) {
			t.Errorf("OrderSignals.Matched = %v, missing %q", rec.OrderSignals.Matched, sig)
		}
	}
	if !reflect.DeepEqual(rec.OrderSignals.CapacityMW, []float64{250}) {
		t.Errorf("CapacityMW = %v, want [250]", rec.OrderSignals.CapacityMW)
	}

	// The natural key is (publisher, canonical URL) and must be reproducible
	// from the outside.
	rawKeys := env.Store.keysUnder(t, "raw/oempress/")
	if len(rawKeys) != 3 {
		t.Errorf("raw artifacts = %v, want 3 (index + 2 pages)", rawKeys)
	}
}

// siemensServer serves a fixture-backed Siemens Energy: a sitemap whose URLs
// point back at the server and one press-release article.
func siemensServer(t *testing.T) (*httptest.Server, *[]string) {
	t.Helper()
	var asked []string
	mux := http.NewServeMux()
	srv := httptest.NewUnstartedServer(nil)

	sitemap := func() string {
		return `<?xml version="1.0" encoding="UTF-8"?>` +
			`<urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9">` +
			`<url><loc>` + srv.URL + `/global/en/home.html</loc></url>` +
			`<url><loc>` + srv.URL + `/global/en/home/press-releases.html</loc></url>` +
			`<url><loc>` + srv.URL + `/global/en/home/press-releases/oman-ipp.html</loc></url>` +
			`</urlset>`
	}
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		asked = append(asked, r.URL.Path)
		switch r.URL.Path {
		case "/global/en.sitemap.xml":
			w.Header().Set("Content-Type", "application/xml")
			_, _ = w.Write([]byte(sitemap()))
		case "/global/en/home/press-releases/oman-ipp.html":
			_, _ = w.Write(fixture(t, "siemens_article.html"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
	srv.Config = &http.Server{Handler: mux}
	srv.Start()
	t.Cleanup(srv.Close)
	return srv, &asked
}

func TestSiemensEnergy_endToEnd(t *testing.T) {
	t.Parallel()

	srv, asked := siemensServer(t)
	env := testDeps(t, nil)
	c := oempress.New(oempress.Config{
		Publishers: []oempress.Publisher{oempress.NewSiemensEnergy(srv.URL + "/global/en.sitemap.xml")},
	})

	runToCompletion(t, c, env.Deps, c.Seeds()[0], 50)

	wantAsked := []string{
		"/global/en.sitemap.xml",
		"/global/en/home/press-releases/oman-ipp.html",
	}
	if !reflect.DeepEqual(*asked, wantAsked) {
		t.Errorf("requests = %v, want %v", *asked, wantAsked)
	}

	envs := env.Store.recordsUnder(t, "records/oempress/press_release/")
	if len(envs) != 1 {
		t.Fatalf("got %d press_release records, want 1", len(envs))
	}
	var rec oempress.PressRelease
	remarshal(t, envs[0].Payload, &rec)
	if rec.Publisher != oempress.SiemensEnergySlug {
		t.Errorf("Publisher = %q", rec.Publisher)
	}
	if !strings.Contains(rec.Title, "Oman’s energy production") {
		t.Errorf("Title = %q", rec.Title)
	}
	if rec.Location != "Muscat/Berlin" {
		t.Errorf("Location = %q", rec.Location)
	}
	if !strings.Contains(rec.Dek, "Misfah and Duqm") {
		t.Errorf("Dek = %q", rec.Dek)
	}
	if got, want := envs[0].ObservedAt.UTC().Format("2006-01-02"), "2026-06-30"; got != want {
		t.Errorf("ObservedAt = %s, want %s (the page's own datePublished)", got, want)
	}
	for _, sig := range []string{"combined_cycle", "gas_turbine"} {
		if !contains(rec.OrderSignals.Matched, sig) {
			t.Errorf("OrderSignals.Matched = %v, missing %q", rec.OrderSignals.Matched, sig)
		}
	}
	if !contains64(rec.OrderSignals.CapacityMW, 2600) {
		t.Errorf("CapacityMW = %v, want 2.6 GW converted to 2600", rec.OrderSignals.CapacityMW)
	}
}

func TestCrawler_secondRunIsDeduplicatedAndIdempotent(t *testing.T) {
	t.Parallel()

	srv, asked := gevServer(t)
	env := testDeps(t, nil)
	c := oempress.New(oempress.Config{
		Publishers: []oempress.Publisher{oempress.NewGEVernova(srv.URL + "/news/subscribe/all/rss.xml")},
	})

	runToCompletion(t, c, env.Deps, c.Seeds()[0], 50)
	before := env.Store.snapshot(t, "records/")
	firstAsked := len(*asked)

	// Second run: the StateStore has claimed both article URLs, so only the
	// feed itself is re-fetched.
	results := runToCompletion(t, c, env.Deps, c.Seeds()[0], 50)
	if got := (*asked)[firstAsked:]; !reflect.DeepEqual(got, []string{"/news/subscribe/all/rss.xml"}) {
		t.Errorf("second run fetched %v, want only the feed", got)
	}
	if !anyNote(results, "2 already seen") {
		t.Errorf("the dedupe was not visible in the notes: %v", notes(results))
	}

	after := env.Store.snapshot(t, "records/")
	if !reflect.DeepEqual(before, after) {
		t.Error("a deduplicated second run changed the record store")
	}
}

func TestCrawler_replayOverwritesInPlace(t *testing.T) {
	t.Parallel()

	srv, _ := gevServer(t)
	env := testDeps(t, nil)
	c := oempress.New(oempress.Config{
		Publishers: []oempress.Publisher{oempress.NewGEVernova(srv.URL + "/news/subscribe/all/rss.xml")},
	})

	// First full crawl, then replay every job with a fresh State (as a
	// redelivered SQS message would): records must be byte-identical, not
	// duplicated.
	runToCompletion(t, c, env.Deps, c.Seeds()[0], 50)
	before := env.Store.snapshot(t, "records/")

	replay := env.Deps
	replay.State = newMemState()
	runToCompletion(t, c, replay, c.Seeds()[0], 50)
	after := env.Store.snapshot(t, "records/")

	if !reflect.DeepEqual(before, after) {
		t.Error("a replay changed the record store; RecordIDs or part keys are not deterministic")
	}
	envs := env.Store.recordsUnder(t, "records/oempress/press_release/")
	if len(envs) != 1 {
		t.Fatalf("after replay: %d records, want 1", len(envs))
	}
}

func TestCrawler_checkpointRecordsLastPublished(t *testing.T) {
	t.Parallel()

	srv, _ := gevServer(t)
	env := testDeps(t, nil)
	c := oempress.New(oempress.Config{
		Publishers: []oempress.Publisher{oempress.NewGEVernova(srv.URL + "/news/subscribe/all/rss.xml")},
	})
	runToCompletion(t, c, env.Deps, c.Seeds()[0], 50)

	raw, err := env.State.GetCheckpoint(context.Background(), "oempress.gevernova")
	if err != nil {
		t.Fatalf("checkpoint: %v", err)
	}
	if !strings.Contains(string(raw), "2026-07-20T07:50:17Z") {
		t.Errorf("checkpoint = %s, want last_published 2026-07-20T07:50:17Z (the newest press pubDate)", raw)
	}
}

func TestCrawler_maxArticlesPerRunTruncates(t *testing.T) {
	t.Parallel()

	srv, asked := gevServer(t)
	env := testDeps(t, nil)
	c := oempress.New(oempress.Config{
		Publishers:        []oempress.Publisher{oempress.NewGEVernova(srv.URL + "/news/subscribe/all/rss.xml")},
		MaxArticlesPerRun: 1,
	})
	results := runToCompletion(t, c, env.Deps, c.Seeds()[0], 50)

	if got := len(*asked); got != 2 {
		t.Errorf("requests = %v, want feed + 1 article", *asked)
	}
	if !anyNote(results, "TRUNCATED") {
		t.Errorf("truncation was not visible in the notes: %v", notes(results))
	}
}

func TestCrawler_indexWithNoPressURLsWarns(t *testing.T) {
	t.Parallel()

	mux := http.NewServeMux()
	srv := httptest.NewUnstartedServer(nil)
	mux.HandleFunc("/news/subscribe/all/rss.xml", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`<?xml version="1.0"?><rss version="2.0"><channel>` +
			`<item><title>x</title><link>` + srv.URL + `/somewhere/else</link></item>` +
			`</channel></rss>`))
	})
	srv.Config = &http.Server{Handler: mux}
	srv.Start()
	t.Cleanup(srv.Close)

	env := testDeps(t, nil)
	c := oempress.New(oempress.Config{
		Publishers: []oempress.Publisher{oempress.NewGEVernova(srv.URL + "/news/subscribe/all/rss.xml")},
	})
	runToCompletion(t, c, env.Deps, c.Seeds()[0], 10)

	if !env.Log.contains("no press-release URLs") {
		t.Error("an index with zero press URLs did not warn; a publisher layout change would go unnoticed")
	}
}

func TestCrawler_unknownPublisherRefused(t *testing.T) {
	t.Parallel()

	c := oempress.New(oempress.Config{})
	env := testDeps(t, nil)
	_, err := c.Handle(context.Background(), core.Job{
		Source: oempress.Name,
		Kind:   core.KindFetch,
		Params: map[string]string{
			oempress.ParamPublisher: "nonesuch",
			oempress.ParamURL:       "https://example.com/feed.xml",
		},
	}, env.Deps)
	if err == nil || !strings.Contains(err.Error(), "not configured") {
		t.Errorf("err = %v, want a not-configured refusal", err)
	}
}

func TestKnownUnavailable_findingsSurvive(t *testing.T) {
	t.Parallel()

	for _, u := range oempress.KnownUnavailable {
		if u.Name == "" || u.URL == "" || u.Reason == "" || u.Blocker == "" || u.VerifiedOn == "" {
			t.Errorf("incomplete catalog entry: %+v", u)
		}
	}
	// The trap this catalog exists for: the site-wide feed that answers 200
	// but is not a press feed.
	found := false
	for _, u := range oempress.KnownUnavailable {
		if strings.Contains(u.URL, "gevernova.com/rss.xml") {
			found = true
		}
	}
	if !found {
		t.Error("the GE Vernova site-wide rss.xml finding is missing from KnownUnavailable")
	}
	for _, d := range oempress.KnownDeferred {
		if d.Name == "" || d.URL == "" || d.Finding == "" || d.VerifiedOn == "" {
			t.Errorf("incomplete deferred entry: %+v", d)
		}
	}
}

// anyNote reports whether any result's Notes contains sub.
func anyNote(results []core.Result, sub string) bool {
	for _, r := range results {
		if strings.Contains(r.Notes, sub) {
			return true
		}
	}
	return false
}

// notes collects every non-empty Notes for a failure message.
func notes(results []core.Result) []string {
	var out []string
	for _, r := range results {
		if r.Notes != "" {
			out = append(out, r.Notes)
		}
	}
	return out
}

// contains reports whether a string slice contains s.
func contains(xs []string, s string) bool {
	for _, x := range xs {
		if x == s {
			return true
		}
	}
	return false
}

// contains64 reports whether a float slice contains v.
func contains64(xs []float64, v float64) bool {
	for _, x := range xs {
		if x == v {
			return true
		}
	}
	return false
}
