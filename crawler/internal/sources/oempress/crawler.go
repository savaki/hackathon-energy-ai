package oempress

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/matt/energy-crawler/internal/core"
	"github.com/matt/energy-crawler/internal/parse/records"
)

// Publisher is one OEM/EPC press office behind the crawler: where its press
// index lives, which of the listed URLs are press releases, and how to read
// one. Implementations must be stateless and safe for concurrent use.
type Publisher interface {
	// Slug identifies the publisher in job params, natural keys and payloads,
	// e.g. "gevernova". It must be stable forever: it is half of every
	// RecordID this package emits.
	Slug() string
	// IndexURL is the discovery document to fetch — an RSS feed or a sitemap.
	IndexURL() string
	// ParseIndex decodes a stored discovery document into article entries.
	ParseIndex(body []byte) ([]IndexEntry, error)
	// WantsArticle reports whether an index entry is a press release worth
	// fetching. It sees the parsed URL so path checks cannot be fooled by
	// query strings.
	WantsArticle(u *url.URL) bool
	// ParseArticle extracts one press release from a stored article page.
	// It returns [ErrNotAnArticle] for a page without article structure,
	// which the crawler logs and skips rather than fails.
	ParseArticle(body []byte, pageURL string) (Article, error)
}

// DefaultMaxArticlesPerRun bounds the article fetches one index parse fans
// out into. Siemens Energy's sitemap lists ~350 press releases; the first run
// against it archives the most recent chunk and later runs — deduplicated by
// StateStore — pick up only what is new, so the backlog drains across runs
// instead of hammering the publisher in one.
const DefaultMaxArticlesPerRun = 100

// DefaultSeenTTL is how long a seen-URL dedupe claim lasts. After it lapses
// the URL is re-fetched and re-parsed, which is deliberately harmless: the
// artifact key is content-addressed and the RecordID is deterministic, so a
// re-crawl of an unchanged release is an overwrite, not a duplicate. Thirty
// days bounds both the dedupe table's size and how stale a silently-edited
// release can get.
const DefaultSeenTTL = 30 * 24 * time.Hour

// Config configures [Crawler]. The zero value is usable and crawls
// [DefaultPublishers].
type Config struct {
	// Publishers are the press offices to crawl. Nil means
	// [DefaultPublishers].
	Publishers []Publisher
	// MaxArticlesPerRun bounds the article fetches from one index parse.
	// Zero means [DefaultMaxArticlesPerRun].
	MaxArticlesPerRun int
	// SeenTTL is the seen-URL dedupe lifetime. Zero means [DefaultSeenTTL].
	SeenTTL time.Duration
	// SchemaVersion is stamped on every emitted envelope. Zero means
	// [SchemaVersion].
	SchemaVersion int
}

// DefaultPublishers returns the adapters verified live on
// [VerificationDate]: GE Vernova and Siemens Energy.
func DefaultPublishers() []Publisher {
	return []Publisher{NewGEVernova(""), NewSiemensEnergy("")}
}

// withDefaults returns a copy of cfg with every unset field filled in.
func (c Config) withDefaults() Config {
	if len(c.Publishers) == 0 {
		c.Publishers = DefaultPublishers()
	}
	if c.MaxArticlesPerRun <= 0 {
		c.MaxArticlesPerRun = DefaultMaxArticlesPerRun
	}
	if c.SeenTTL <= 0 {
		c.SeenTTL = DefaultSeenTTL
	}
	if c.SchemaVersion <= 0 {
		c.SchemaVersion = SchemaVersion
	}
	return c
}

// publisher returns the configured publisher with the given slug.
func (c Config) publisher(slug string) (Publisher, bool) {
	for _, p := range c.Publishers {
		if p.Slug() == slug {
			return p, true
		}
	}
	return nil, false
}

// Crawler fetches and parses OEM/EPC press releases. It implements
// [core.Crawler] and is safe for concurrent use.
//
// The crawl is two fetch generations deep, and every generation stores its
// bytes before anything parses them:
//
//	discover        → one fetch per configured publisher (its index document)
//	fetch  index    → store verbatim, enqueue parse
//	parse  index    → enqueue a fetch per new press-release URL
//	fetch  article  → store verbatim, enqueue parse
//	parse  article  → emit one press_release record
//
// Putting the fan-out decision in the parse stage means the whole crawl is
// replayable from stored artifacts with no further requests to a publisher.
type Crawler struct {
	cfg Config
}

// New returns the oempress crawler. Registration is left to the caller so the
// CLI and the Lambda handler wire it explicitly rather than through an init()
// side effect.
func New(cfg Config) *Crawler {
	return &Crawler{cfg: cfg.withDefaults()}
}

// compile-time assertion that the contract is satisfied.
var _ core.Crawler = (*Crawler)(nil)

// Name returns the registry key, [Name].
func (c *Crawler) Name() string { return Name }

// Config returns the effective configuration, defaults applied.
func (c *Crawler) Config() Config { return c.cfg }

// RobotsRestricted reports false: verified on 2026-08-08, gevernova.com
// disallows only Drupal internals (/core/, /profiles/) and siemens-energy.com
// disallows only /xy/; neither touches a press or sitemap path this crawler
// fetches. Declared explicitly so the posture is a recorded answer, not an
// omission. Robots enforcement itself lives in the fetch layer — no request
// here sets AllowRobotsDisallowed.
func (c *Crawler) RobotsRestricted() bool { return false }

// Seeds returns one discover job, which fans out into one index fetch per
// configured publisher.
func (c *Crawler) Seeds() []core.Job {
	return []core.Job{{
		Source:   Name,
		Kind:     core.KindDiscover,
		Priority: 4,
	}}
}

// Handle executes one job. See [Crawler] for the job graph.
func (c *Crawler) Handle(ctx context.Context, job core.Job, deps core.Deps) (core.Result, error) {
	switch job.Kind {
	case core.KindDiscover:
		return c.discover(job)
	case core.KindFetch:
		return c.fetch(ctx, job, deps)
	case core.KindParse:
		return c.parse(ctx, job, deps)
	default:
		return core.Result{}, fmt.Errorf("oempress: unsupported job kind %q", job.Kind)
	}
}

// discover fans out one index fetch per configured publisher. A job naming a
// single publisher narrows it to that one, which is what makes a targeted
// re-crawl cheap.
func (c *Crawler) discover(job core.Job) (core.Result, error) {
	pubs := c.cfg.Publishers
	if slug := strings.TrimSpace(job.Params[ParamPublisher]); slug != "" {
		p, ok := c.cfg.publisher(slug)
		if !ok {
			return core.Result{}, fmt.Errorf("oempress: discover names publisher %q, which is not configured", slug)
		}
		pubs = []Publisher{p}
	}
	jobs := make([]core.Job, 0, len(pubs))
	for _, p := range pubs {
		jobs = append(jobs, core.Job{
			Source: Name,
			Kind:   core.KindFetch,
			Params: map[string]string{
				ParamPublisher: p.Slug(),
				ParamURL:       p.IndexURL(),
				ParamDoc:       string(DocIndex),
			},
		})
	}
	return core.Result{
		NextJobs: jobs,
		Notes:    fmt.Sprintf("oempress discover: %d publisher(s)", len(jobs)),
	}, nil
}

// fetch retrieves one URL — an index document or an article — and stores it
// verbatim. It makes no decisions about what to fetch next; that is the parse
// stage's job.
func (c *Crawler) fetch(ctx context.Context, job core.Job, deps core.Deps) (core.Result, error) {
	target := strings.TrimSpace(job.Params[ParamURL])
	if target == "" {
		return core.Result{}, fmt.Errorf("oempress: fetch job has no %s param", ParamURL)
	}
	slug := strings.TrimSpace(job.Params[ParamPublisher])
	pub, ok := c.cfg.publisher(slug)
	if !ok {
		return core.Result{}, fmt.Errorf("oempress: fetch names publisher %q, which is not configured", slug)
	}
	if err := checkSameSite(pub.IndexURL(), target); err != nil {
		return core.Result{}, err
	}
	doc := DocKind(strings.TrimSpace(job.Params[ParamDoc]))
	if doc == "" {
		doc = DocArticle
	}
	if deps.HTTP == nil {
		return core.Result{}, fmt.Errorf("oempress: nil HTTP client")
	}

	resp, err := deps.HTTP.Do(ctx, core.Request{
		Method: "GET",
		URL:    target,
		// Both index documents change often and articles almost never, which
		// makes conditional requests worth having in both directions: a 304
		// on the Siemens sitemap is the common case between press cycles.
		ConditionalKey: Name + ":" + target,
	})
	if err != nil {
		return core.Result{}, fmt.Errorf("oempress: fetch %s: %w", target, err)
	}

	fetchedAt := resp.FetchedAt
	if fetchedAt.IsZero() {
		fetchedAt = now(deps)
	}
	if fetchedAt.IsZero() {
		return core.Result{}, fmt.Errorf("oempress: fetch needs a clock or a response timestamp")
	}
	if resp.NotModified && len(resp.Body) == 0 {
		return core.Result{NotModified: true, Notes: fmt.Sprintf("oempress fetch: %s unchanged (304)", target)}, nil
	}

	raw := RawArticle
	if doc == DocIndex {
		raw = RawIndex
	}
	key := artifactKey(raw, fetchedAt, resp.Body, artifactFilename(slug, doc, target))
	meta := map[string]string{
		MetaSourceURL: resp.FinalURL,
		MetaFetchedAt: fetchedAt.UTC().Format(time.RFC3339),
		MetaDataset:   raw,
		MetaPublisher: slug,
		MetaDoc:       string(doc),
	}
	if v := strings.TrimSpace(job.Params[ParamPublishedAt]); v != "" {
		meta[MetaPublishedAt] = v
	}
	existed, err := storeArtifact(ctx, deps.Store, key, resp.Body, meta)
	if err != nil {
		return core.Result{}, err
	}

	parseParams := map[string]string{
		ParamArtifactKey: key,
		ParamPublisher:   slug,
		ParamDoc:         string(doc),
		ParamSourceURL:   resp.FinalURL,
		ParamFetchedAt:   meta[MetaFetchedAt],
	}
	if v := meta[MetaPublishedAt]; v != "" {
		parseParams[ParamPublishedAt] = v
	}
	return core.Result{
		ArtifactKeys: []string{key},
		NotModified:  existed,
		NextJobs: []core.Job{{
			Source:     Name,
			Kind:       core.KindParse,
			Params:     parseParams,
			EnqueuedAt: fetchedAt,
		}},
		Notes: fmt.Sprintf("oempress fetch: %s %s %s, %d bytes", slug, doc, target, len(resp.Body)),
	}, nil
}

// artifactFilename builds a readable artifact filename from the URL path.
func artifactFilename(slug string, doc DocKind, target string) string {
	name := target
	if u, err := url.Parse(target); err == nil {
		name = strings.Trim(u.EscapedPath(), "/")
	}
	if name == "" {
		name = "root"
	}
	ext := ".html"
	if doc == DocIndex {
		ext = ".xml"
	}
	return slug + "-" + string(doc) + "-" + name + ext
}

// parse dispatches on the document kind recorded when the artifact was stored.
func (c *Crawler) parse(ctx context.Context, job core.Job, deps core.Deps) (core.Result, error) {
	key := strings.TrimSpace(job.Params[ParamArtifactKey])
	if key == "" {
		return core.Result{}, fmt.Errorf("oempress: parse job has no %s param", ParamArtifactKey)
	}
	body, meta, err := loadArtifact(ctx, deps.Store, key)
	if err != nil {
		return core.Result{}, err
	}
	sourceURL, fetchedAt, err := provenance(job, meta)
	if err != nil {
		return core.Result{}, err
	}
	slug := pickParam(job, meta, ParamPublisher)
	pub, ok := c.cfg.publisher(slug)
	if !ok {
		return core.Result{}, fmt.Errorf("oempress: artifact %q names publisher %q, which is not configured", key, slug)
	}

	switch doc := DocKind(pickParam(job, meta, ParamDoc)); doc {
	case DocIndex:
		return c.parseIndex(ctx, body, pub, sourceURL, deps)
	case DocArticle, "":
		return c.parseArticle(ctx, body, pub, sourceURL, key, fetchedAt,
			parseArticleTime(pickParam(job, meta, ParamPublishedAt)), deps)
	default:
		return core.Result{}, fmt.Errorf("oempress: unknown %s %q", ParamDoc, doc)
	}
}

// parseIndex fans out one article fetch per new press-release URL.
//
// New-ness is a StateStore claim: a URL already marked Seen is skipped, which
// is what keeps a nightly run from re-enqueueing a 350-article archive. When
// no StateStore is wired (local one-shot runs), everything within the per-run
// cap is enqueued — harmless, because fetch and parse are idempotent all the
// way down.
func (c *Crawler) parseIndex(ctx context.Context, body []byte, pub Publisher, sourceURL string, deps core.Deps) (core.Result, error) {
	log := logger(deps)
	entries, err := pub.ParseIndex(body)
	if err != nil {
		return core.Result{}, fmt.Errorf("oempress: %s: %w", pub.Slug(), err)
	}

	var next []core.Job
	var claimed []string
	// unclaim releases every Seen claim taken in this call; used on the error
	// paths so a failed fan-out does not swallow those URLs until the TTL
	// lapses.
	unclaim := func() {
		for _, k := range claimed {
			if err := deps.State.Unsee(ctx, k); err != nil {
				log.Warn("oempress: unsee failed; the URL is muted until the TTL lapses", "key", k, "err", err)
			}
		}
	}

	listed, wanted, skippedSeen, skippedOffsite, truncated := 0, 0, 0, 0, false
	var latest time.Time
	for _, e := range entries {
		listed++
		canon, err := CanonicalURL(e.URL)
		if err != nil {
			log.Warn("oempress: unusable index URL", "publisher", pub.Slug(), "url", e.URL, "err", err)
			continue
		}
		u, _ := url.Parse(canon)
		if !pub.WantsArticle(u) {
			continue
		}
		wanted++
		if e.PublishedAt.After(latest) {
			latest = e.PublishedAt
		}
		if err := checkSameSite(pub.IndexURL(), canon); err != nil {
			skippedOffsite++
			log.Warn("oempress: skipping index entry", "publisher", pub.Slug(), "err", err)
			continue
		}
		if len(next) >= c.cfg.MaxArticlesPerRun {
			truncated = true
			continue
		}
		if deps.State != nil {
			seenKey := seenKey(pub.Slug(), canon)
			seen, err := deps.State.Seen(ctx, seenKey, c.cfg.SeenTTL)
			if err != nil {
				unclaim()
				return core.Result{}, fmt.Errorf("oempress: %s: seen %s: %w", pub.Slug(), canon, err)
			}
			if seen {
				skippedSeen++
				continue
			}
			claimed = append(claimed, seenKey)
		}
		params := map[string]string{
			ParamPublisher: pub.Slug(),
			ParamURL:       canon,
			ParamDoc:       string(DocArticle),
		}
		if !e.PublishedAt.IsZero() {
			params[ParamPublishedAt] = e.PublishedAt.UTC().Format(time.RFC3339)
		}
		next = append(next, core.Job{Source: Name, Kind: core.KindFetch, Params: params})
	}

	if wanted == 0 {
		// A press index with no press URLs is a layout change at the
		// publisher, not a quiet week: both live indexes carried press URLs
		// when verified. Loud, so it is noticed before the dataset silently
		// flatlines.
		log.Warn("oempress: index lists no press-release URLs — the publisher's layout may have changed",
			"publisher", pub.Slug(), "url", sourceURL, "listed", listed, "verified_on", VerificationDate)
	}
	if err := c.saveCheckpoint(ctx, deps, pub.Slug(), latest); err != nil {
		unclaim()
		return core.Result{}, err
	}

	notes := fmt.Sprintf("oempress index: %s, %d listed, %d press, %d new fetches, %d already seen",
		pub.Slug(), listed, wanted, len(next), skippedSeen)
	if truncated {
		notes += fmt.Sprintf(" (TRUNCATED at %d; the rest drain on later runs)", c.cfg.MaxArticlesPerRun)
	}
	if skippedOffsite > 0 {
		notes += fmt.Sprintf(", %d off-site refused", skippedOffsite)
	}
	return core.Result{NextJobs: next, Notes: notes}, nil
}

// seenKey is the StateStore dedupe key for one article URL.
func seenKey(slug, canonURL string) string {
	return Name + ":seen:" + slug + ":" + canonURL
}

// checkpointState is the per-publisher cursor stored in the StateStore: the
// newest publish date the index has ever listed. It is observability first — a
// checkpoint that stops advancing means the feed went stale — and a future
// cutoff second; it is deliberately not used to skip entries, because the
// Siemens sitemap is undated and a date cutoff there would skip everything.
type checkpointState struct {
	// LastPublished is the newest index-listed publish date seen so far.
	LastPublished time.Time `json:"last_published"`
}

// checkpointKey names the per-publisher checkpoint.
func checkpointKey(slug string) string { return Name + "." + slug }

// saveCheckpoint advances the publisher's last-published cursor, never
// rewinding it: an index that re-orders is not a press office un-publishing.
func (c *Crawler) saveCheckpoint(ctx context.Context, deps core.Deps, slug string, latest time.Time) error {
	if deps.State == nil || latest.IsZero() {
		return nil
	}
	var cp checkpointState
	if raw, err := deps.State.GetCheckpoint(ctx, checkpointKey(slug)); err != nil {
		return fmt.Errorf("oempress: %s: load checkpoint: %w", slug, err)
	} else if len(raw) > 0 {
		if err := json.Unmarshal(raw, &cp); err != nil {
			return fmt.Errorf("oempress: %s: decode checkpoint: %w", slug, err)
		}
	}
	if !latest.After(cp.LastPublished) {
		return nil
	}
	cp.LastPublished = latest.UTC()
	raw, err := json.Marshal(cp)
	if err != nil {
		return fmt.Errorf("oempress: %s: encode checkpoint: %w", slug, err)
	}
	if err := deps.State.PutCheckpoint(ctx, checkpointKey(slug), raw); err != nil {
		return fmt.Errorf("oempress: %s: save checkpoint: %w", slug, err)
	}
	return nil
}

// parseArticle emits the one record an article page yields.
func (c *Crawler) parseArticle(ctx context.Context, body []byte, pub Publisher, sourceURL, artifactKey string, fetchedAt, indexPublished time.Time, deps core.Deps) (core.Result, error) {
	log := logger(deps)
	art, err := pub.ParseArticle(body, sourceURL)
	if err != nil {
		// A press-release-shaped URL serving a page with no article structure
		// is expected — discovery documents list section pages too — and is a
		// no-op, not a failure. A page that HAS article structure we can no
		// longer read comes back as a real error and fails the job.
		if errors.Is(err, ErrNotAnArticle) {
			log.Debug("oempress: page is not an article", "publisher", pub.Slug(), "url", sourceURL)
			return core.Result{Notes: fmt.Sprintf("oempress article: %s is not an article", sourceURL)}, nil
		}
		return core.Result{}, fmt.Errorf("oempress: %s: %s: %w", pub.Slug(), sourceURL, err)
	}
	if art.Title == "" {
		// An article without a headline cannot be presented and almost
		// certainly means extraction broke; refuse rather than emit a blank.
		return core.Result{}, fmt.Errorf("oempress: %s: %s: article has no title", pub.Slug(), sourceURL)
	}
	if art.Body == "" {
		log.Warn("oempress: article body extracted empty — the publisher's page layout may have changed",
			"publisher", pub.Slug(), "url", sourceURL, "layout_verified_on", VerificationDate)
	}

	canon, err := CanonicalURL(sourceURL)
	if err != nil {
		return core.Result{}, err
	}
	if art.PublishedAt.IsZero() {
		if art.PublishedAt = indexPublished; art.PublishedAt.IsZero() {
			log.Warn("oempress: article carries no publish date anywhere",
				"publisher", pub.Slug(), "url", sourceURL)
		}
	}

	rec := PressRelease{
		Publisher:    pub.Slug(),
		URL:          canon,
		Title:        art.Title,
		PublishedAt:  art.PublishedAt,
		UpdatedAt:    art.UpdatedAt,
		Location:     art.Location,
		Dek:          art.Dek,
		Body:         art.Body,
		OrderSignals: DeriveOrderSignals(art.Title, art.Dek, art.Body),
	}

	// ObservedAt is the publisher's own notion of when the fact was true: the
	// last-modified time when published, else the publish time. Never the
	// fetch time.
	observedAt := rec.PublishedAt
	if rec.UpdatedAt.After(observedAt) {
		observedAt = rec.UpdatedAt
	}

	w, err := records.NewBatchWriter(deps.Store, records.BatchConfig{
		Source:    Source,
		Dataset:   DatasetPressRelease,
		Partition: fetchedAt,
		// Required: every article parsed on one day lands in the same
		// (source, dataset, dt=) partition, and without a per-artifact
		// discriminator the second writer's part-0000 destroys the first's.
		Discriminator: records.DiscriminatorFromKey(artifactKey),
		Meta:          map[string]string{MetaPublisher: pub.Slug(), MetaSourceURL: sourceURL},
	})
	if err != nil {
		return core.Result{}, fmt.Errorf("oempress: %s: %w", pub.Slug(), err)
	}
	defer func() { _ = w.Close(ctx) }()

	b := records.Builder{
		Source:        Source,
		Dataset:       DatasetPressRelease,
		SourceURL:     sourceURL,
		ArtifactKey:   artifactKey,
		FetchedAt:     fetchedAt,
		SchemaVersion: c.cfg.SchemaVersion,
	}
	env, err := b.Envelope([]string{pub.Slug(), canon}, observedAt, rec)
	if err != nil {
		return core.Result{}, fmt.Errorf("oempress: %s: %s: %w", pub.Slug(), canon, err)
	}
	if err := w.Write(ctx, env); err != nil {
		return core.Result{}, fmt.Errorf("oempress: %s: %s: %w", pub.Slug(), canon, err)
	}
	if err := w.Close(ctx); err != nil {
		return core.Result{}, fmt.Errorf("oempress: %s: close: %w", pub.Slug(), err)
	}

	return core.Result{
		RecordKeys:  w.Keys(),
		RecordCount: w.Count(),
		Notes: fmt.Sprintf("oempress article: %s %q, published %s, signals %v, %d MW figure(s)",
			pub.Slug(), rec.Title, orUndated(rec.PublishedAt), rec.OrderSignals.Matched, len(rec.OrderSignals.CapacityMW)),
	}, nil
}

// orUndated renders a publish date for a note, naming the absence explicitly.
func orUndated(t time.Time) string {
	if t.IsZero() {
		return "undated"
	}
	return t.UTC().Format("2006-01-02")
}
