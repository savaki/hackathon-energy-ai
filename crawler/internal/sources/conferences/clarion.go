package conferences

import (
	"bytes"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	"context"

	"github.com/matt/energy-crawler/internal/core"
	"github.com/matt/energy-crawler/internal/parse/jsonld"
	"github.com/matt/energy-crawler/internal/parse/records"
)

// ClarionName is the registry key for the Clarion Events crawler.
const ClarionName = "conferences.clarion"

// ClarionPublisher is the [EventRecord.Publisher] value for this family.
const ClarionPublisher = "clarion"

// ClarionSite is one Clarion Events conference site.
//
// Discovery is sitemap-driven: SitemapURL is fetched, the child sitemaps whose
// names match [ClarionConfig.SitemapPatterns] are fetched in turn, and every URL
// they list becomes a page fetch. That is far cheaper and far more precise than
// crawling the site — powergen.com's speaker sitemap is 18 KB and names all 86
// speaker pages exactly.
type ClarionSite struct {
	// Slug is the site's identifier within this package, e.g. "powergen".
	Slug string
	// Name is the human name of the event.
	Name string
	// SitemapURL is the sitemap index. Note the host: powergen.com and
	// dtech-events.com redirect between apex and www, and the fetch client
	// refuses cross-host redirects, so the URL must already be the one that
	// answers 200.
	SitemapURL string
	// Organiser, Venue, City and Country come from configuration; the pages
	// publish none of them.
	Organiser, Venue, City, Country string
	// Verified records the date the sitemap layout was confirmed live. Empty
	// means the site is configured on the strength of the shared CMS rather
	// than a live check — a run that finds nothing for it is a configuration
	// question, not a bug.
	Verified string
}

// Publisher returns [ClarionPublisher]. It is a method so that a record builder
// takes its publisher from the site rather than from a package constant, which
// is what would have to change first if these sites ever left Clarion.
func (s ClarionSite) Publisher() string { return ClarionPublisher }

// DefaultClarionSites are the Clarion Events energy conferences.
//
// robots.txt for all four was read on 2026-08-06: powergen.com serves
// "Allow: /"; the other three disallow only /themes/ and /sites/. None of them
// restricts the speaker or agenda paths.
//
// The sitemap layout was confirmed live for powergen and distributech (both
// serve __media/sitemap_speakers.xml from a sitemap index). dtech-events and
// infocastinc declare the same sitemap URL in robots.txt and run the same CMS
// but were not fetched, so they carry no Verified date.
var DefaultClarionSites = []ClarionSite{
	{
		Slug: "powergen", Name: "POWERGEN International",
		SitemapURL: "https://www.powergen.com/sitemap.xml",
		Organiser:  "Clarion Events", Country: "United States",
		Verified: VerificationDate,
	},
	{
		Slug: "distributech", Name: "DISTRIBUTECH International",
		SitemapURL: "https://www.distributech.com/sitemap.xml",
		Organiser:  "Clarion Events", Country: "United States",
		Verified: VerificationDate,
	},
	{
		// Apex, not www: www.dtech-events.com 301s to the apex and the fetch
		// client refuses cross-host redirects by policy.
		Slug: "dtech-data-ai", Name: "DTECH Data & AI",
		SitemapURL: "https://dtech-events.com/sitemap.xml",
		Organiser:  "Clarion Events", Country: "United States",
	},
	{
		Slug: "infocast", Name: "Infocast Energy Events",
		SitemapURL: "https://www.infocastinc.com/sitemap.xml",
		Organiser:  "Clarion Events", Country: "United States",
	},
}

// DefaultClarionSitemapPatterns select the child sitemaps worth fetching.
//
// Matching is a case-insensitive substring on the child sitemap's URL. The
// index lists 29 children on powergen.com, most of them sponsor and news
// sections; these three patterns pick out the speaker roster and the agenda and
// leave the rest alone, which is the difference between 240 page fetches and
// several thousand.
var DefaultClarionSitemapPatterns = []string{"speaker", "session", "agenda"}

// DefaultClarionMaxPages bounds the page fetches one child sitemap fans out
// into. powergen.com's largest is 156 URLs; the cap exists so a CMS change that
// merges every section into one sitemap cannot turn a scheduled run into a
// site-wide crawl.
const DefaultClarionMaxPages = 1000

// ClarionConfig configures [ClarionCrawler]. The zero value is usable and
// crawls [DefaultClarionSites].
type ClarionConfig struct {
	// Sites are the conference sites to crawl. Nil means
	// [DefaultClarionSites].
	Sites []ClarionSite
	// SitemapPatterns select child sitemaps by substring. Nil means
	// [DefaultClarionSitemapPatterns]. An empty non-nil slice means every child
	// sitemap, which is almost never what you want.
	SitemapPatterns []string
	// MaxPagesPerSitemap bounds the page fetches from one child sitemap. Zero
	// means [DefaultClarionMaxPages].
	MaxPagesPerSitemap int
	// SchemaVersion is stamped on every emitted envelope. Zero means
	// [SchemaVersion].
	SchemaVersion int
}

// withDefaults returns a copy of cfg with every unset field filled in.
func (c ClarionConfig) withDefaults() ClarionConfig {
	if len(c.Sites) == 0 {
		c.Sites = slices.Clone(DefaultClarionSites)
	} else {
		c.Sites = slices.Clone(c.Sites)
	}
	if c.SitemapPatterns == nil {
		c.SitemapPatterns = slices.Clone(DefaultClarionSitemapPatterns)
	}
	if c.MaxPagesPerSitemap <= 0 {
		c.MaxPagesPerSitemap = DefaultClarionMaxPages
	}
	if c.SchemaVersion <= 0 {
		c.SchemaVersion = SchemaVersion
	}
	return c
}

// site returns the configured site with the given slug.
func (c ClarionConfig) site(slug string) (ClarionSite, bool) {
	for _, s := range c.Sites {
		if s.Slug == slug {
			return s, true
		}
	}
	return ClarionSite{}, false
}

// wanted reports whether a child sitemap URL matches any configured pattern.
func (c ClarionConfig) wanted(loc string) bool {
	if len(c.SitemapPatterns) == 0 {
		return true
	}
	lower := strings.ToLower(loc)
	for _, p := range c.SitemapPatterns {
		if p != "" && strings.Contains(lower, strings.ToLower(p)) {
			return true
		}
	}
	return false
}

// ClarionCrawler fetches and parses the Clarion Events conference sites. It
// implements [core.Crawler] and is safe for concurrent use.
//
// The crawl is four job generations deep, and every generation stores its bytes
// before anything parses them:
//
//	discover        → one fetch per configured site (its sitemap index)
//	fetch  index    → store, enqueue parse
//	parse  index    → emit the event record, enqueue a fetch per matching child sitemap
//	fetch  urlset   → store, enqueue parse
//	parse  urlset   → enqueue a fetch per page URL, carrying the <lastmod>
//	fetch  page     → store, enqueue parse
//	parse  page     → emit speaker and session records
//
// Putting the fan-out decisions in the *parse* stage rather than the fetch
// stage means the entire crawl is replayable from stored artifacts with no
// further requests to the publisher.
type ClarionCrawler struct {
	cfg ClarionConfig
}

// NewClarion returns a Clarion crawler.
func NewClarion(cfg ClarionConfig) *ClarionCrawler {
	return &ClarionCrawler{cfg: cfg.withDefaults()}
}

// compile-time assertion that the contract is satisfied.
var _ core.Crawler = (*ClarionCrawler)(nil)

// Name returns the registry key, [ClarionName].
func (c *ClarionCrawler) Name() string { return ClarionName }

// Config returns the effective configuration, defaults applied.
func (c *ClarionCrawler) Config() ClarionConfig { return c.cfg }

// RobotsRestricted reports false. All four sites permit the speaker and agenda
// paths; the two disallow rules any of them serve cover /themes/ and /sites/,
// which hold assets we do not fetch. Verified 2026-08-06.
func (c *ClarionCrawler) RobotsRestricted() bool { return false }

// Seeds returns one discover job.
func (c *ClarionCrawler) Seeds() []core.Job {
	return []core.Job{{
		Source:   ClarionName,
		Kind:     core.KindDiscover,
		Priority: 4,
	}}
}

// Handle executes one job. See [ClarionCrawler] for the job graph.
func (c *ClarionCrawler) Handle(ctx context.Context, job core.Job, deps core.Deps) (core.Result, error) {
	switch job.Kind {
	case core.KindDiscover:
		return c.discover(job)
	case core.KindFetch:
		return c.fetch(ctx, job, deps)
	case core.KindParse:
		return c.parse(ctx, job, deps)
	default:
		return core.Result{}, fmt.Errorf("conferences: %s: unsupported job kind %q", ClarionName, job.Kind)
	}
}

// discover fans out one sitemap-index fetch per configured site.
func (c *ClarionCrawler) discover(job core.Job) (core.Result, error) {
	sites := c.cfg.Sites
	if slug := strings.TrimSpace(job.Params[ParamEvent]); slug != "" {
		s, ok := c.cfg.site(slug)
		if !ok {
			return core.Result{}, fmt.Errorf("conferences: %s: discover names site %q, which is not configured",
				ClarionName, slug)
		}
		sites = []ClarionSite{s}
	}
	jobs := make([]core.Job, 0, len(sites))
	for _, s := range sites {
		jobs = append(jobs, core.Job{
			Source: ClarionName,
			Kind:   core.KindFetch,
			Params: map[string]string{
				ParamEvent: s.Slug,
				ParamURL:   s.SitemapURL,
				ParamDoc:   string(DocSitemapIndex),
			},
		})
	}
	return core.Result{
		NextJobs: jobs,
		Notes:    fmt.Sprintf("clarion discover: %d site(s)", len(jobs)),
	}, nil
}

// fetch retrieves one URL — a sitemap or a page — and stores it verbatim. It
// makes no decisions about what to fetch next; that is the parse stage's job.
func (c *ClarionCrawler) fetch(ctx context.Context, job core.Job, deps core.Deps) (core.Result, error) {
	target := strings.TrimSpace(job.Params[ParamURL])
	if target == "" {
		return core.Result{}, fmt.Errorf("conferences: %s: fetch job has no %s param", ClarionName, ParamURL)
	}
	slug := strings.TrimSpace(job.Params[ParamEvent])
	site, ok := c.cfg.site(slug)
	if !ok {
		return core.Result{}, fmt.Errorf("conferences: %s: fetch names site %q, which is not configured",
			ClarionName, slug)
	}
	if err := checkSameSite(site.SitemapURL, target); err != nil {
		return core.Result{}, err
	}
	doc := DocKind(strings.TrimSpace(job.Params[ParamDoc]))
	if doc == "" {
		doc = DocPage
	}
	if deps.HTTP == nil {
		return core.Result{}, fmt.Errorf("conferences: %s: nil HTTP client", ClarionName)
	}

	resp, err := deps.HTTP.Do(ctx, core.Request{
		Method:         "GET",
		URL:            target,
		ConditionalKey: ClarionName + ":" + target,
	})
	if err != nil {
		return core.Result{}, fmt.Errorf("conferences: %s: fetch %s: %w", ClarionName, target, err)
	}

	fetchedAt := resp.FetchedAt
	if fetchedAt.IsZero() {
		fetchedAt = now(deps)
	}
	if fetchedAt.IsZero() {
		return core.Result{}, fmt.Errorf("conferences: %s: fetch needs a clock or a response timestamp", ClarionName)
	}
	if resp.NotModified && len(resp.Body) == 0 {
		return core.Result{NotModified: true, Notes: fmt.Sprintf("clarion fetch: %s unchanged (304)", target)}, nil
	}

	raw := RawPage
	if doc == DocSitemapIndex || doc == DocSitemapURLSet {
		raw = RawSitemap
	}
	key := artifactKey(raw, fetchedAt, resp.Body, clarionFilename(slug, doc, target))
	meta := map[string]string{
		MetaSourceURL: resp.FinalURL,
		MetaFetchedAt: fetchedAt.UTC().Format(time.RFC3339),
		MetaDataset:   raw,
		MetaEvent:     slug,
		MetaDoc:       string(doc),
	}
	if v := strings.TrimSpace(job.Params[ParamLastMod]); v != "" {
		meta[MetaLastMod] = v
	}
	existed, err := storeArtifact(ctx, deps.Store, key, resp.Body, meta)
	if err != nil {
		return core.Result{}, err
	}

	parseParams := map[string]string{
		ParamArtifactKey: key,
		ParamEvent:       slug,
		ParamDoc:         string(doc),
		ParamURL:         resp.FinalURL,
		ParamSourceURL:   resp.FinalURL,
		ParamFetchedAt:   meta[MetaFetchedAt],
	}
	if v := meta[MetaLastMod]; v != "" {
		parseParams[ParamLastMod] = v
	}
	return core.Result{
		ArtifactKeys: []string{key},
		NotModified:  existed,
		NextJobs: []core.Job{{
			Source:     ClarionName,
			Kind:       core.KindParse,
			Params:     parseParams,
			EnqueuedAt: fetchedAt,
		}},
		Notes: fmt.Sprintf("clarion fetch: %s %s, %d bytes", doc, target, len(resp.Body)),
	}, nil
}

// checkSameSite refuses to fetch a URL from a different host than the site's
// own sitemap.
//
// Sitemap contents are publisher-controlled but are still input: a compromised
// or misconfigured sitemap listing an off-site URL would otherwise turn this
// crawler into an open redirect against whatever host it names, using our
// user-agent and our politeness budget. The sitemaps protocol requires child
// sitemaps and URLs to be under the same host anyway, so nothing legitimate is
// lost.
func checkSameSite(siteURL, target string) error {
	base, err := url.Parse(siteURL)
	if err != nil {
		return fmt.Errorf("conferences: %s: bad site URL %q: %w", ClarionName, siteURL, err)
	}
	u, err := url.Parse(target)
	if err != nil {
		return fmt.Errorf("conferences: %s: bad target URL %q: %w", ClarionName, target, err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("conferences: %s: refusing non-HTTP target %q", ClarionName, target)
	}
	if !strings.EqualFold(u.Hostname(), base.Hostname()) || defaultedPort(u) != defaultedPort(base) {
		return fmt.Errorf("conferences: %s: refusing off-site target %q (site is %s)",
			ClarionName, target, base.Host)
	}
	return nil
}

// defaultedPort returns a URL's port with the scheme default filled in, so
// "https://x" and "https://x:443" compare equal and "https://x:8443" does not.
// The port is part of the origin: a different port is a different server, which
// is the check's whole point.
func defaultedPort(u *url.URL) string {
	if p := u.Port(); p != "" {
		return p
	}
	if u.Scheme == "http" {
		return "80"
	}
	return "443"
}

// clarionFilename builds a readable artifact filename from the URL path.
func clarionFilename(slug string, doc DocKind, target string) string {
	name := target
	if u, err := url.Parse(target); err == nil {
		name = strings.Trim(u.EscapedPath(), "/")
	}
	if name == "" {
		name = "root"
	}
	ext := ".html"
	if doc == DocSitemapIndex || doc == DocSitemapURLSet {
		ext = ".xml"
	}
	return slug + "-" + string(doc) + "-" + name + ext
}

// parse dispatches on the document kind recorded when the artifact was stored.
func (c *ClarionCrawler) parse(ctx context.Context, job core.Job, deps core.Deps) (core.Result, error) {
	key := strings.TrimSpace(job.Params[ParamArtifactKey])
	if key == "" {
		return core.Result{}, fmt.Errorf("conferences: %s: parse job has no %s param", ClarionName, ParamArtifactKey)
	}
	body, meta, err := loadArtifact(ctx, deps.Store, key)
	if err != nil {
		return core.Result{}, err
	}
	sourceURL, fetchedAt, err := provenance(job, meta)
	if err != nil {
		return core.Result{}, err
	}
	slug := pickParam(job, meta, ParamEvent)
	site, ok := c.cfg.site(slug)
	if !ok {
		return core.Result{}, fmt.Errorf("conferences: %s: artifact %q names site %q, which is not configured",
			ClarionName, key, slug)
	}
	doc := DocKind(pickParam(job, meta, ParamDoc))

	switch doc {
	case DocSitemapIndex:
		return c.parseIndex(ctx, body, site, sourceURL, key, fetchedAt, deps)
	case DocSitemapURLSet:
		return c.parseURLSet(body, site, sourceURL)
	case DocPage, "":
		lastMod := parseSitemapTime(pickParam(job, meta, ParamLastMod))
		return c.parsePage(ctx, body, site, sourceURL, key, fetchedAt, lastMod, deps)
	default:
		return core.Result{}, fmt.Errorf("conferences: %s: unknown %s %q", ClarionName, ParamDoc, doc)
	}
}

// parseIndex emits the event record and fans out to the matching child
// sitemaps.
//
// The event record's ObservedAt is zero: a sitemap index carries no <lastmod>
// on its children — verified — and the site publishes no event dates in
// structured form, so there is no source timestamp to use. Substituting the
// fetch time would misrepresent a fetch as an observation.
func (c *ClarionCrawler) parseIndex(ctx context.Context, body []byte, site ClarionSite, sourceURL, artifactKey string, fetchedAt time.Time, deps core.Deps) (core.Result, error) {
	sm, err := ParseSitemap(bytes.NewReader(body))
	if err != nil {
		return core.Result{}, fmt.Errorf("conferences: %s: %s: %w", ClarionName, site.Slug, err)
	}
	if sm.Kind != SitemapIndex {
		return core.Result{}, fmt.Errorf("conferences: %s: %s: expected a sitemapindex at %s, got a %s",
			ClarionName, site.Slug, sourceURL, sm.Kind)
	}

	var next []core.Job
	for _, e := range sm.Entries {
		if !c.cfg.wanted(e.Loc) {
			continue
		}
		if err := checkSameSite(site.SitemapURL, e.Loc); err != nil {
			logger(deps).Warn("clarion: skipping sitemap entry", "site", site.Slug, "err", err)
			continue
		}
		next = append(next, core.Job{
			Source: ClarionName,
			Kind:   core.KindFetch,
			Params: map[string]string{
				ParamEvent: site.Slug,
				ParamURL:   e.Loc,
				ParamDoc:   string(DocSitemapURLSet),
			},
			EnqueuedAt: fetchedAt,
		})
	}

	w, err := newTripleWriter(deps.Store, fetchedAt, artifactKey, map[string]string{
		MetaEvent: site.Slug, MetaSourceURL: sourceURL,
	})
	if err != nil {
		return core.Result{}, err
	}
	defer w.close(ctx)

	b := records.Builder{
		Source: Source, SourceURL: sourceURL, ArtifactKey: artifactKey,
		FetchedAt: fetchedAt, SchemaVersion: c.cfg.SchemaVersion,
	}
	ev := EventRecord{
		Publisher: site.Publisher(),
		Slug:      site.Slug,
		Name:      site.Name,
		Organiser: site.Organiser,
		Venue:     site.Venue,
		City:      site.City,
		Country:   site.Country,
		URL:       sourceURL,
	}
	if err := w.write(ctx, DatasetEvent, b, []string{site.Publisher(), site.Slug}, time.Time{}, ev); err != nil {
		return core.Result{}, err
	}
	if err := w.close(ctx); err != nil {
		return core.Result{}, err
	}

	if len(next) == 0 {
		// The Verified date earns its keep here. A site whose sitemap layout
		// was confirmed live and now selects nothing has changed; a site
		// configured on inference and selecting nothing was probably never
		// right. Those need different reactions, so the warning says which.
		logger(deps).Warn("clarion: no child sitemap matched the configured patterns",
			"site", site.Slug, "children", len(sm.Entries),
			"patterns", c.cfg.SitemapPatterns,
			"layout_verified_on", orUnverified(site.Verified))
	}

	return core.Result{
		RecordKeys:  w.keys(),
		RecordCount: w.count(),
		NextJobs:    next,
		Notes: fmt.Sprintf("clarion index: %s, %d child sitemaps, %d selected",
			site.Slug, len(sm.Entries), len(next)),
	}, nil
}

// parseURLSet fans out one page fetch per listed URL, carrying the <lastmod>
// forward as the record's eventual ObservedAt.
func (c *ClarionCrawler) parseURLSet(body []byte, site ClarionSite, sourceURL string) (core.Result, error) {
	sm, err := ParseSitemap(bytes.NewReader(body))
	if err != nil {
		return core.Result{}, fmt.Errorf("conferences: %s: %s: %w", ClarionName, site.Slug, err)
	}
	if sm.Kind != SitemapURLSet {
		return core.Result{}, fmt.Errorf("conferences: %s: %s: expected a urlset at %s, got a %s",
			ClarionName, site.Slug, sourceURL, sm.Kind)
	}

	var next []core.Job
	truncated := sm.Truncated
	for _, e := range sm.Entries {
		if len(next) >= c.cfg.MaxPagesPerSitemap {
			truncated = true
			break
		}
		if err := checkSameSite(site.SitemapURL, e.Loc); err != nil {
			continue
		}
		params := map[string]string{
			ParamEvent: site.Slug,
			ParamURL:   e.Loc,
			ParamDoc:   string(DocPage),
		}
		if !e.LastMod.IsZero() {
			params[ParamLastMod] = e.LastMod.UTC().Format(time.RFC3339)
		}
		next = append(next, core.Job{Source: ClarionName, Kind: core.KindFetch, Params: params})
	}
	notes := fmt.Sprintf("clarion urlset: %s, %d URLs, %d page fetches", site.Slug, len(sm.Entries), len(next))
	if truncated {
		notes += fmt.Sprintf(" (TRUNCATED at %d)", c.cfg.MaxPagesPerSitemap)
	}
	return core.Result{NextJobs: next, Notes: notes}, nil
}

// parsePage emits the speaker or session records one page yields.
func (c *ClarionCrawler) parsePage(ctx context.Context, body []byte, site ClarionSite, sourceURL, artifactKey string, fetchedAt, lastMod time.Time, deps core.Deps) (core.Result, error) {
	log := logger(deps)
	page, err := ParseClarionPage(body, ClarionPageOptions{
		Site: site, PageURL: sourceURL, LastMod: lastMod,
	})
	for _, e := range page.Errors {
		log.Warn("clarion: malformed JSON-LD block", "site", site.Slug, "url", sourceURL, "err", e)
	}
	if page.UnresolvedPerformers > 0 {
		log.Warn("clarion: session lists performers with no URL to key them by; they cannot join "+
			"to a speaker record",
			"site", site.Slug, "url", sourceURL, "count", page.UnresolvedPerformers)
	}
	if err != nil {
		// A page with no structured data is expected — the sitemaps list
		// section index pages alongside the individual ones — and is a no-op,
		// not a failure. A page that HAS structured data we no longer
		// recognise is a regression and is returned as an error.
		if errors.Is(err, jsonld.ErrNoBlocks) {
			log.Debug("clarion: page carries no JSON-LD", "site", site.Slug, "url", sourceURL)
			return core.Result{Notes: fmt.Sprintf("clarion page: %s carries no JSON-LD", sourceURL)}, nil
		}
		return core.Result{}, err
	}

	w, err := newTripleWriter(deps.Store, fetchedAt, artifactKey, map[string]string{
		MetaEvent: site.Slug, MetaSourceURL: sourceURL,
	})
	if err != nil {
		return core.Result{}, err
	}
	defer w.close(ctx)

	b := records.Builder{
		Source: Source, SourceURL: sourceURL, ArtifactKey: artifactKey,
		FetchedAt: fetchedAt, SchemaVersion: c.cfg.SchemaVersion,
	}
	withLinkedIn := 0
	for _, s := range page.Speakers {
		if s.LinkedInURL != "" {
			withLinkedIn++
		}
		if err := w.write(ctx, DatasetSpeaker, b,
			[]string{site.Publisher(), site.Slug, s.SpeakerID}, s.UpdatedAt, s); err != nil {
			return core.Result{}, err
		}
	}
	for _, s := range page.Sessions {
		if err := w.write(ctx, DatasetSession, b,
			[]string{site.Publisher(), site.Slug, s.SessionID}, s.UpdatedAt, s); err != nil {
			return core.Result{}, err
		}
	}
	if err := w.close(ctx); err != nil {
		return core.Result{}, err
	}

	return core.Result{
		RecordKeys:  w.keys(),
		RecordCount: w.count(),
		Notes: fmt.Sprintf("clarion page: %s, %d speaker(s) (%d with LinkedIn), %d session(s)",
			sourceURL, len(page.Speakers), withLinkedIn, len(page.Sessions)),
	}, nil
}
