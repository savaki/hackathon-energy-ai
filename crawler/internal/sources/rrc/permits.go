package rrc

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/matt/energy-crawler/internal/core"
	"github.com/matt/energy-crawler/internal/parse/records"
)

// PermitsConfig configures a [PermitsCrawler]. The zero value is the verified
// production configuration.
type PermitsConfig struct {
	// IndexURL overrides [DefaultDatasetsIndexURL].
	IndexURL string
	// LinkURL overrides the GoAnywhere link resolved from the index. When set,
	// discovery skips the index fetch entirely (used in tests and for a
	// targeted re-pull).
	LinkURL string
	// Label overrides [DailyPermitsLabel], the index row discovery matches.
	Label string
	// Filename overrides [DailyPermitsFilename] within the GoDrive listing.
	Filename string
}

// PermitsCrawler ingests the W-1 drilling-permit daily master file. It is
// stateless and safe for concurrent use.
type PermitsCrawler struct {
	indexURL string
	linkURL  string
	label    string
	filename string
}

var _ core.Crawler = (*PermitsCrawler)(nil)

// NewPermits returns a crawler configured by cfg, falling back to the
// documented defaults for absent values.
func NewPermits(cfg PermitsConfig) *PermitsCrawler {
	c := &PermitsCrawler{
		indexURL: cfg.IndexURL,
		linkURL:  cfg.LinkURL,
		label:    cfg.Label,
		filename: cfg.Filename,
	}
	if c.indexURL == "" {
		c.indexURL = DefaultDatasetsIndexURL
	}
	if c.label == "" {
		c.label = DailyPermitsLabel
	}
	if c.filename == "" {
		c.filename = DailyPermitsFilename
	}
	return c
}

// Name returns the registry key, "rrc.permits".
func (c *PermitsCrawler) Name() string { return PermitsName }

// Seeds returns the single discovery job that starts a crawl.
func (c *PermitsCrawler) Seeds() []core.Job {
	return []core.Job{c.job(core.KindDiscover, nil)}
}

// Handle executes one job.
func (c *PermitsCrawler) Handle(ctx context.Context, job core.Job, deps core.Deps) (core.Result, error) {
	switch job.Kind {
	case core.KindDiscover:
		return c.discover(ctx, job, deps)
	case core.KindFetch:
		return c.fetch(ctx, job, deps)
	case core.KindParse:
		return c.parse(ctx, job, deps)
	default:
		return core.Result{}, fmt.Errorf("rrc.permits: unsupported job kind %q", job.Kind)
	}
}

// permitsCheckpoint is the persisted cursor: which version of the daily file
// was last ingested. Modified is the GoDrive listing's own timestamp, not
// ours, so the cursor moves exactly when the publisher's does.
type permitsCheckpoint struct {
	Version  int       `json:"version"`
	Modified time.Time `json:"modified,omitzero"`
	SHA256   string    `json:"sha256,omitempty"`
}

// discover resolves the GoAnywhere link, reads its listing, and enqueues a
// fetch when the daily file is newer than the checkpoint.
//
// The link URL is looked up on the datasets index by row label rather than
// pinned by UUID, so a rotated share heals itself; the verified UUID in
// [DefaultDailyPermitsLinkURL] is the fallback when the index is unreadable.
func (c *PermitsCrawler) discover(ctx context.Context, job core.Job, deps core.Deps) (core.Result, error) {
	log := logger(deps)
	linkURL := c.linkURL
	if linkURL == "" {
		linkURL = c.resolveLink(ctx, deps)
	}

	resp, err := deps.HTTP.Do(ctx, core.Request{URL: linkURL})
	if err != nil {
		return core.Result{}, fmt.Errorf("rrc.permits: fetching GoAnywhere listing %s: %w", linkURL, err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return core.Result{}, fmt.Errorf("rrc.permits: GoAnywhere listing %s: status %d", linkURL, resp.StatusCode)
	}
	listing, err := ParseGoDriveListing(resp.Body)
	if err != nil {
		return core.Result{}, err
	}
	f, ok := listing.Find(c.filename)
	if !ok {
		return core.Result{}, fmt.Errorf("rrc.permits: %s not in GoAnywhere listing %s (%d files)",
			c.filename, linkURL, len(listing.Files))
	}

	cp, err := c.loadCheckpoint(ctx, deps)
	if err != nil {
		return core.Result{}, err
	}
	force := job.Params[ParamForce] == "true"
	if !force && !f.Modified.IsZero() && !f.Modified.After(cp.Modified) {
		return core.Result{
			NotModified: true,
			Notes: fmt.Sprintf("%s unchanged (listing modified %s, checkpoint %s)",
				c.filename, f.Modified.Format(time.RFC3339), cp.Modified.Format(time.RFC3339)),
		}, nil
	}

	params := map[string]string{
		ParamLinkURL:  linkURL,
		ParamFilename: c.filename,
		ParamModified: f.Modified.UTC().Format(time.RFC3339),
	}
	if force {
		params[ParamForce] = "true"
	}
	log.Info("rrc.permits: daily file changed", "modified", f.Modified, "size", f.Size)
	return core.Result{
		NextJobs: []core.Job{c.job(core.KindFetch, params)},
		Notes:    fmt.Sprintf("enqueued fetch of %s (modified %s, %s)", c.filename, f.Modified.Format(time.RFC3339), f.Size),
	}, nil
}

// resolveLink finds the daily file's GoAnywhere link on the datasets index.
// Any failure degrades to the verified default rather than aborting the crawl:
// the index is a convenience, the share is the source.
//
// The index request is conditional ([core.Request.ConditionalKey]); on 304 the
// page cannot have changed since the fallback UUID was verified, so the
// fallback is used without a warning. (Live on 2026-08-08 the page is served
// with x-cache: CONFIG_NOCACHE and no validators, so this is future-proofing,
// not an optimisation that fires today.)
func (c *PermitsCrawler) resolveLink(ctx context.Context, deps core.Deps) string {
	log := logger(deps)
	resp, err := deps.HTTP.Do(ctx, core.Request{
		URL:            c.indexURL,
		ConditionalKey: PermitsName + ":index",
	})
	switch {
	case err != nil:
		log.Warn("rrc.permits: datasets index unreachable; using verified link", "url", c.indexURL, "err", err)
		return DefaultDailyPermitsLinkURL
	case resp.NotModified:
		return DefaultDailyPermitsLinkURL
	case resp.StatusCode < 200 || resp.StatusCode >= 300:
		log.Warn("rrc.permits: datasets index error status; using verified link", "url", c.indexURL, "status", resp.StatusCode)
		return DefaultDailyPermitsLinkURL
	}
	link, ok := findDatasetLink(resp.Body, c.label)
	if !ok {
		log.Warn("rrc.permits: label not found on datasets index; using verified link", "label", c.label)
		return DefaultDailyPermitsLinkURL
	}
	if link != DefaultDailyPermitsLinkURL {
		log.Warn("rrc.permits: datasets index lists a different link than the verified default",
			"index", link, "default", DefaultDailyPermitsLinkURL)
	}
	return link
}

// fetch downloads the daily file through the GoAnywhere postback flow, stores
// it verbatim, advances the checkpoint and enqueues the parse.
func (c *PermitsCrawler) fetch(ctx context.Context, job core.Job, deps core.Deps) (core.Result, error) {
	linkURL := job.Params[ParamLinkURL]
	if linkURL == "" {
		linkURL = c.linkURL
	}
	if linkURL == "" {
		linkURL = DefaultDailyPermitsLinkURL
	}
	filename := job.Params[ParamFilename]
	if filename == "" {
		filename = c.filename
	}

	// Step 1: a fresh listing GET establishes the JSF session. The session and
	// ViewState from the discover job cannot be reused — the fetch may run
	// minutes later on a different worker.
	resp, err := deps.HTTP.Do(ctx, core.Request{URL: linkURL})
	if err != nil {
		return core.Result{}, fmt.Errorf("rrc.permits: fetching GoAnywhere listing %s: %w", linkURL, err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return core.Result{}, fmt.Errorf("rrc.permits: GoAnywhere listing %s: status %d", linkURL, resp.StatusCode)
	}
	listing, err := ParseGoDriveListing(resp.Body)
	if err != nil {
		return core.Result{}, err
	}
	f, ok := listing.Find(filename)
	if !ok {
		return core.Result{}, fmt.Errorf("rrc.permits: %s not in GoAnywhere listing %s", filename, linkURL)
	}
	cookie, err := sessionCookie(resp)
	if err != nil {
		return core.Result{}, err
	}
	postURL, err := goDrivePostURL(linkURL)
	if err != nil {
		return core.Result{}, err
	}

	// Step 2: the JSF postback answers 302 to /link/godrivedownload, which the
	// fetch layer follows on the same host, converting POST to GET per RFC
	// 9110; the terminal response is the file bytes.
	dl, err := deps.HTTP.Do(ctx, core.Request{
		Method:  "POST",
		URL:     postURL,
		Headers: map[string]string{"Cookie": cookie},
		FormValues: map[string]string{
			"fileList_SUBMIT":       "1",
			"javax.faces.ViewState": listing.ViewState,
			f.SubmitParam:           f.SubmitParam,
		},
	})
	if err != nil {
		return core.Result{}, fmt.Errorf("rrc.permits: downloading %s: %w", filename, err)
	}
	if dl.StatusCode < 200 || dl.StatusCode >= 300 {
		return core.Result{}, fmt.Errorf("rrc.permits: downloading %s: status %d", filename, dl.StatusCode)
	}
	if !looksLikeDailyFile(dl.Body) {
		return core.Result{}, fmt.Errorf("rrc.permits: download of %s does not look like an OGA049M export (%d bytes starting %q)",
			filename, len(dl.Body), snippetOf(dl.Body))
	}

	fetchedAt := dl.FetchedAt
	if fetchedAt.IsZero() {
		fetchedAt = now(deps)
	}
	key := artifactKey(DatasetDrillingPermits, fetchedAt, dl.Body, filename)
	existed, err := storeArtifact(ctx, deps.Store, key, dl.Body, map[string]string{
		MetaSourceURL: linkURL,
		MetaFetchedAt: fetchedAt.UTC().Format(time.RFC3339),
		MetaDataset:   DatasetDrillingPermits,
		MetaFilename:  filename,
	})
	if err != nil {
		return core.Result{}, err
	}

	if err := c.saveCheckpoint(ctx, deps, job.Params[ParamModified], dl.Body); err != nil {
		return core.Result{}, err
	}

	parseParams := map[string]string{
		ParamArtifactKey: key,
		ParamSourceURL:   linkURL,
		ParamFetchedAt:   fetchedAt.UTC().Format(time.RFC3339),
	}
	notes := fmt.Sprintf("stored %d bytes of %s", len(dl.Body), filename)
	if existed {
		notes = fmt.Sprintf("%s already stored (identical bytes); re-parsing is idempotent", filename)
	}
	return core.Result{
		ArtifactKeys: []string{key},
		NotModified:  existed,
		NextJobs:     []core.Job{c.job(core.KindParse, parseParams)},
		Notes:        notes,
	}, nil
}

// parse decodes a stored daily file and emits one record per permit.
func (c *PermitsCrawler) parse(ctx context.Context, job core.Job, deps core.Deps) (core.Result, error) {
	key := job.Params[ParamArtifactKey]
	if key == "" {
		return core.Result{}, fmt.Errorf("rrc.permits: parse job has no %s param", ParamArtifactKey)
	}
	body, meta, err := loadArtifact(ctx, deps.Store, key)
	if err != nil {
		return core.Result{}, err
	}
	srcURL, fetchedAt, err := provenance(job, meta)
	if err != nil {
		return core.Result{}, err
	}

	permits, skipped, err := ParseDailyFile(body)
	if err != nil {
		return core.Result{}, err
	}

	b := records.Builder{
		Source:        Source,
		Dataset:       DatasetDrillingPermits,
		SourceURL:     srcURL,
		ArtifactKey:   key,
		FetchedAt:     fetchedAt,
		SchemaVersion: SchemaVersion,
	}
	w, err := records.NewBatchWriter(deps.Store, records.BatchConfig{
		Source:        Source,
		Dataset:       DatasetDrillingPermits,
		Partition:     fetchedAt,
		Discriminator: records.DiscriminatorFromKey(key),
		Meta:          map[string]string{"artifact_key": key},
	})
	if err != nil {
		return core.Result{}, fmt.Errorf("rrc.permits: creating batch writer: %w", err)
	}
	defer w.Close(ctx) //nolint:errcheck // idempotent; the success path checks the error

	for i, p := range permits {
		env, err := b.Envelope([]string{p.StatusNumber}, permitObservedAt(p), p)
		if err != nil {
			return core.Result{}, fmt.Errorf("rrc.permits: envelope for permit %d (%s): %w", i+1, p.StatusNumber, err)
		}
		if err := w.Write(ctx, env); err != nil {
			return core.Result{}, fmt.Errorf("rrc.permits: writing permit %s: %w", p.StatusNumber, err)
		}
	}
	if err := w.Close(ctx); err != nil {
		return core.Result{}, fmt.Errorf("rrc.permits: finalising records: %w", err)
	}
	notes := fmt.Sprintf("%d permits", len(permits))
	if skipped > 0 {
		notes += fmt.Sprintf(", %d unrecognised lines skipped", skipped)
	}
	return core.Result{
		RecordKeys:  w.Keys(),
		RecordCount: w.Count(),
		Notes:       notes,
	}, nil
}

// permitObservedAt is the source's own notion of when the permit fact was
// last true: the amendment date when amended, else the issue date, else the
// application received date.
func permitObservedAt(p DrillingPermit) time.Time {
	switch {
	case !p.Amended.IsZero():
		return p.Amended
	case !p.Issued.IsZero():
		return p.Issued
	default:
		return p.AppReceived
	}
}

func (c *PermitsCrawler) loadCheckpoint(ctx context.Context, deps core.Deps) (permitsCheckpoint, error) {
	if deps.State == nil {
		return permitsCheckpoint{Version: 1}, nil
	}
	raw, err := deps.State.GetCheckpoint(ctx, PermitsName)
	if err != nil {
		return permitsCheckpoint{}, fmt.Errorf("rrc.permits: loading checkpoint: %w", err)
	}
	if len(raw) == 0 {
		return permitsCheckpoint{Version: 1}, nil
	}
	var cp permitsCheckpoint
	if err := json.Unmarshal(raw, &cp); err != nil {
		return permitsCheckpoint{}, fmt.Errorf("rrc.permits: decoding checkpoint: %w", err)
	}
	return cp, nil
}

// saveCheckpoint records the listing timestamp the fetch was enqueued for and
// the hash of what was actually downloaded. A missing state store is not an
// error: a one-shot replay has no cursor to keep.
func (c *PermitsCrawler) saveCheckpoint(ctx context.Context, deps core.Deps, modified string, body []byte) error {
	if deps.State == nil {
		return nil
	}
	cp := permitsCheckpoint{Version: 1, SHA256: records.HashBytes(body)}
	if t, err := time.Parse(time.RFC3339, modified); err == nil {
		cp.Modified = t
	}
	encoded, err := json.Marshal(cp)
	if err != nil {
		return fmt.Errorf("rrc.permits: encoding checkpoint: %w", err)
	}
	if err := deps.State.PutCheckpoint(ctx, PermitsName, encoded); err != nil {
		return fmt.Errorf("rrc.permits: saving checkpoint: %w", err)
	}
	return nil
}

func (c *PermitsCrawler) job(kind core.JobKind, params map[string]string) core.Job {
	return core.Job{
		ID:     jobID(PermitsName, kind, params),
		Source: PermitsName,
		Kind:   kind,
		Params: params,
		// The daily file is the earliest ground-level signal in this package;
		// let it jump a backfilling pipeline pull.
		Priority: 10,
	}
}

// jobID returns the deterministic identifier for a job. Equal params in any
// map iteration order produce the same ID.
func jobID(source string, kind core.JobKind, params map[string]string) string {
	parts := make([]string, 0, len(params)*2)
	for _, k := range slices.Sorted(maps.Keys(params)) {
		parts = append(parts, k, params[k])
	}
	return records.RecordID(source, string(kind), parts...)
}

// looksLikeDailyFile reports whether body plausibly starts with an OGA049M
// type-01 record rather than an HTML error page. Storing a JSF error page
// under a .dat key would produce a parse failure days later.
func looksLikeDailyFile(body []byte) bool {
	if len(body) < 9 {
		return false
	}
	if body[0] != '0' || body[1] != '1' {
		return false
	}
	for _, ch := range body[2:9] {
		if ch < '0' || ch > '9' {
			return false
		}
	}
	return true
}

// snippetOf renders the first bytes of a body printably for error messages.
func snippetOf(body []byte) string {
	const n = 40
	s := body
	if len(s) > n {
		s = s[:n]
	}
	return strings.Map(func(r rune) rune {
		if r < 32 || r > 126 {
			return '.'
		}
		return r
	}, string(s))
}

// tableRowRe splits the datasets index into <tr> chunks; thRe and mftLinkRe
// pull the row label and its GoAnywhere link out of one chunk.
var (
	tableRowRe = regexp.MustCompile(`(?s)<tr[ >].*?</tr>`)
	thRe       = regexp.MustCompile(`(?s)<th[^>]*>(.*?)</th>`)
	mftLinkRe  = regexp.MustCompile(`href="(https://mft\.rrc\.texas\.gov/link/[0-9a-fA-F-]+)"`)
	tagRe      = regexp.MustCompile(`<[^>]+>`)
)

// findDatasetLink locates the GoAnywhere link whose index row label matches
// label. Matching is whitespace-collapsed and case-insensitive because the
// CMS wraps labels across lines.
func findDatasetLink(body []byte, label string) (string, bool) {
	want := normLabel(label)
	for _, row := range tableRowRe.FindAll(body, -1) {
		th := thRe.FindSubmatch(row)
		if th == nil {
			continue
		}
		got := normLabel(html.UnescapeString(tagRe.ReplaceAllString(string(th[1]), " ")))
		if got != want {
			continue
		}
		if m := mftLinkRe.FindSubmatch(row); m != nil {
			return string(m[1]), true
		}
	}
	return "", false
}

// normLabel collapses whitespace and case for index-label comparison.
func normLabel(s string) string {
	return strings.ToLower(strings.Join(strings.Fields(s), " "))
}
