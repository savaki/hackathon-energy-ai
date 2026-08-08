package counties

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/matt/energy-crawler/internal/core"
	"github.com/matt/energy-crawler/internal/parse/records"
)

// NameLegistar is the registry key for the Legistar agenda crawler.
const NameLegistar = "counties.legistar"

// DefaultInitialLookbackDays is how far back a first run reaches when no
// checkpoint exists. Agendas post about a week ahead and minutes trail a
// meeting by weeks, so thirty days captures a full recent cycle without
// walking years of history on a cold start.
const DefaultInitialLookbackDays = 30

// DefaultMaxLookbackDays bounds a resumed run. A checkpoint that has not
// moved for a year would otherwise re-walk that whole span; past this the
// crawler clamps and logs, and the operator seeds the rest deliberately.
const DefaultMaxLookbackDays = 365

// Config configures [Crawler]. The zero value is production: live API,
// [DefaultCatalog], full page size.
type Config struct {
	// BaseURL overrides [DefaultBaseURL]. Tests point it at an httptest
	// server.
	BaseURL string
	// Clients are the governments to crawl. Nil means [DefaultCatalog].
	Clients []Client
	// InitialLookbackDays is the window a first run covers when no checkpoint
	// exists. Defaults to [DefaultInitialLookbackDays].
	InitialLookbackDays int
	// MaxLookbackDays clamps a resumed run. Defaults to
	// [DefaultMaxLookbackDays].
	MaxLookbackDays int
	// PageSize is the $top sent on every listing request, and the fullness
	// threshold that triggers a $skip follow-up. Defaults to [MaxPageSize];
	// tests shrink it to exercise pagination with small fixtures.
	PageSize int
	// SchemaVersion is stamped on every emitted envelope. Zero means
	// [SchemaVersion].
	SchemaVersion int
}

// withDefaults returns a copy of cfg with every unset field filled in.
func (c Config) withDefaults() Config {
	if c.BaseURL == "" {
		c.BaseURL = DefaultBaseURL
	}
	c.BaseURL = strings.TrimSuffix(c.BaseURL, "/")
	if len(c.Clients) == 0 {
		c.Clients = slices.Clone(DefaultCatalog)
	} else {
		c.Clients = slices.Clone(c.Clients)
	}
	if c.InitialLookbackDays <= 0 {
		c.InitialLookbackDays = DefaultInitialLookbackDays
	}
	if c.MaxLookbackDays <= 0 {
		c.MaxLookbackDays = DefaultMaxLookbackDays
	}
	if c.PageSize <= 0 || c.PageSize > MaxPageSize {
		c.PageSize = MaxPageSize
	}
	if c.SchemaVersion <= 0 {
		c.SchemaVersion = SchemaVersion
	}
	return c
}

// client returns the configured client with the given slug.
func (c Config) client(slug string) (Client, bool) {
	for _, cl := range c.Clients {
		if cl.Slug == slug {
			return cl, true
		}
	}
	return Client{}, false
}

// Crawler walks the Granicus Legistar Web API for every catalog client. It
// implements [core.Crawler] and is safe for concurrent use.
//
// The job graph per client is:
//
//	discover                → fetch(events, skip=0)
//	fetch(events, skip=N)   → parse(events page)          [stores page verbatim]
//	parse(events page)      → agenda_event records
//	                        → fetch(items, skip=0) per event
//	                        → fetch(events, skip=N+page) if the page was full
//	                        → checkpoint advance (after records are durable)
//	fetch(items, skip=N)    → parse(items page)           [stores page verbatim]
//	parse(items page)       → agenda_item records
//	                        → fetch(items, skip=N+page) if the page was full
type Crawler struct {
	cfg Config
}

// NewLegistar returns the Legistar agenda crawler. The zero Config is usable.
//
// Registration is left to the caller so the CLI and the Lambda handler wire it
// explicitly rather than through an init() side effect.
func NewLegistar(cfg Config) *Crawler {
	return &Crawler{cfg: cfg.withDefaults()}
}

// compile-time assertion that the contract is satisfied.
var _ core.Crawler = (*Crawler)(nil)

// Name implements [core.Crawler].
func (c *Crawler) Name() string { return NameLegistar }

// Config returns the effective configuration, defaults applied.
func (c *Crawler) Config() Config { return c.cfg }

// RobotsRestricted reports false: webapi.legistar.com served no robots.txt at
// all (HTTP 404) when verified on 2026-08-08, which RFC 9309 §2.3.1.3 treats
// as unrestricted; it is also a vendor-documented public REST API. Declared
// explicitly so the posture is a recorded answer, not an omission.
func (c *Crawler) RobotsRestricted() bool { return false }

// Seeds implements [core.Crawler]. One discover job; date windows come from
// checkpoints at run time, not from the seed, so a seed enqueued days ago
// still does the right thing.
func (c *Crawler) Seeds() []core.Job {
	return []core.Job{newJob(core.KindDiscover, 5, nil)}
}

// Handle implements [core.Crawler]. It is idempotent: a re-run stores the
// same content-addressed artifact keys and emits the same RecordIDs into the
// same part keys.
func (c *Crawler) Handle(ctx context.Context, job core.Job, deps core.Deps) (core.Result, error) {
	switch job.Kind {
	case core.KindDiscover:
		return c.discover(ctx, job, deps)
	case core.KindFetch:
		return c.fetch(ctx, job, deps)
	case core.KindParse:
		return c.parse(ctx, job, deps)
	default:
		return core.Result{}, fmt.Errorf("counties: %s: unsupported job kind %q", NameLegistar, job.Kind)
	}
}

// discover turns each client's checkpoint into a date window and enqueues the
// first events-page fetch. A job naming a single client narrows to it, which
// is what makes a targeted re-crawl cheap.
func (c *Crawler) discover(ctx context.Context, job core.Job, deps core.Deps) (core.Result, error) {
	log := logger(deps)
	clients := c.cfg.Clients
	if slug := strings.TrimSpace(job.Params[ParamClient]); slug != "" {
		cl, ok := c.cfg.client(slug)
		if !ok {
			return core.Result{}, fmt.Errorf("counties: %s: discover names client %q, which is not in the catalog",
				NameLegistar, slug)
		}
		clients = []Client{cl}
	}

	now := deps.Clock.Now().UTC()
	jobs := make([]core.Job, 0, len(clients))
	var notes []string
	for _, cl := range clients {
		cp, err := LoadCheckpoint(ctx, deps.State, cl.Slug)
		if err != nil {
			return core.Result{}, err
		}
		from := now.AddDate(0, 0, -c.cfg.InitialLookbackDays)
		resumed := false
		if d, ok := cp.Date(); ok {
			// Inclusive resume: minutes and late revisions land on a meeting
			// after its date, and re-reading a day is an upsert.
			from = d
			resumed = true
			if oldest := now.AddDate(0, 0, -c.cfg.MaxLookbackDays); from.Before(oldest) {
				log.Warn("counties: checkpoint older than MaxLookbackDays, clamping",
					"client", cl.Slug, "checkpoint", cp.LastEventDate,
					"clamped_to", oldest.Format(CheckpointLayout))
				from = oldest
			}
		}
		if from.After(now) {
			from = now
		}
		jobs = append(jobs, newJob(core.KindFetch, 5, map[string]string{
			ParamDoc:    RawEvents,
			ParamClient: cl.Slug,
			ParamFrom:   from.Format(CheckpointLayout),
			ParamSkip:   "0",
		}))
		notes = append(notes, fmt.Sprintf("%s from %s (resumed=%t)",
			cl.Slug, from.Format(CheckpointLayout), resumed))
	}
	return core.Result{
		NextJobs: jobs,
		Notes:    "legistar discover: " + strings.Join(notes, "; "),
	}, nil
}

// fetch retrieves one listing page — events or items — and stores it verbatim
// before anything parses it, so a parser fix is replayable against bytes
// already held.
func (c *Crawler) fetch(ctx context.Context, job core.Job, deps core.Deps) (core.Result, error) {
	if deps.HTTP == nil {
		return core.Result{}, fmt.Errorf("counties: %s: nil HTTP client", NameLegistar)
	}
	slug := strings.TrimSpace(job.Params[ParamClient])
	if _, ok := c.cfg.client(slug); !ok {
		return core.Result{}, fmt.Errorf("counties: %s: fetch job names client %q, which is not in the catalog",
			NameLegistar, slug)
	}
	skip, err := paramInt(job, ParamSkip)
	if err != nil {
		return core.Result{}, err
	}

	var target, name string
	switch doc := job.Params[ParamDoc]; doc {
	case RawEvents:
		from, perr := time.Parse(CheckpointLayout, job.Params[ParamFrom])
		if perr != nil {
			return core.Result{}, fmt.Errorf("counties: %s: fetch job has bad %s %q: %v",
				NameLegistar, ParamFrom, job.Params[ParamFrom], perr)
		}
		target = eventsURL(c.cfg.BaseURL, slug, from, c.cfg.PageSize, skip)
		name = fmt.Sprintf("%s-events-%s-skip%d.json", slug, job.Params[ParamFrom], skip)
	case RawItems:
		eventID, perr := paramInt(job, ParamEventID)
		if perr != nil {
			return core.Result{}, perr
		}
		target = itemsURL(c.cfg.BaseURL, slug, eventID, c.cfg.PageSize, skip)
		name = fmt.Sprintf("%s-event%d-items-skip%d.json", slug, eventID, skip)
	default:
		return core.Result{}, fmt.Errorf("counties: %s: fetch job has unknown %s %q", NameLegistar, ParamDoc, doc)
	}

	resp, err := deps.HTTP.Do(ctx, core.Request{Method: "GET", URL: target})
	if err != nil {
		return core.Result{}, fmt.Errorf("counties: %s: fetch %s: %w", NameLegistar, target, err)
	}
	fetchedAt := resp.FetchedAt
	if fetchedAt.IsZero() {
		fetchedAt = deps.Clock.Now()
	}

	// Decode far enough to fail loudly on the API's 200-shaped errors and no
	// further: real parsing belongs to the parse job, against stored bytes.
	switch job.Params[ParamDoc] {
	case RawEvents:
		if _, derr := decodeArray[legistarEvent](resp.Body); derr != nil {
			return core.Result{}, fmt.Errorf("counties: %s: %s: %w", NameLegistar, target, derr)
		}
	case RawItems:
		if _, derr := decodeArray[legistarEventItem](resp.Body); derr != nil {
			return core.Result{}, fmt.Errorf("counties: %s: %s: %w", NameLegistar, target, derr)
		}
	}

	key := artifactKey(job.Params[ParamDoc], fetchedAt, resp.Body, name)
	meta := map[string]string{
		MetaSourceURL: resp.FinalURL,
		MetaFetchedAt: fetchedAt.UTC().Format(time.RFC3339),
		MetaClient:    slug,
		MetaDoc:       job.Params[ParamDoc],
	}
	existed, err := storeArtifact(ctx, deps.Store, key, resp.Body, meta)
	if err != nil {
		return core.Result{}, err
	}

	// The parse job inherits every param of the fetch job (client, from, skip,
	// event denormalisation) plus the artifact it must read.
	parseParams := map[string]string{
		ParamArtifactKey: key,
		ParamSourceURL:   resp.FinalURL,
		ParamFetchedAt:   meta[MetaFetchedAt],
	}
	for k, v := range job.Params {
		parseParams[k] = v
	}
	return core.Result{
		ArtifactKeys: []string{key},
		NotModified:  existed,
		NextJobs:     []core.Job{newJob(core.KindParse, 5, parseParams)},
		Notes:        fmt.Sprintf("legistar fetch: %s (%d bytes, cached=%t)", name, len(resp.Body), existed),
	}, nil
}

// parse dispatches a parse job to the right page decoder.
func (c *Crawler) parse(ctx context.Context, job core.Job, deps core.Deps) (core.Result, error) {
	switch doc := job.Params[ParamDoc]; doc {
	case RawEvents:
		return c.parseEvents(ctx, job, deps)
	case RawItems:
		return c.parseItems(ctx, job, deps)
	default:
		return core.Result{}, fmt.Errorf("counties: %s: parse job has unknown %s %q", NameLegistar, ParamDoc, doc)
	}
}

// parseEvents turns a stored events page into agenda_event records, fans out
// one items fetch per meeting, pages forward if the page was full, and — only
// after every record is durably written — advances the client's checkpoint.
func (c *Crawler) parseEvents(ctx context.Context, job core.Job, deps core.Deps) (core.Result, error) {
	slug := strings.TrimSpace(job.Params[ParamClient])
	cl, ok := c.cfg.client(slug)
	if !ok {
		return core.Result{}, fmt.Errorf("counties: %s: parse job names client %q, which is not in the catalog",
			NameLegistar, slug)
	}
	key := job.Params[ParamArtifactKey]
	if key == "" {
		return core.Result{}, fmt.Errorf("counties: %s: parse job has no %s param", NameLegistar, ParamArtifactKey)
	}
	body, meta, err := loadArtifact(ctx, deps.Store, key)
	if err != nil {
		return core.Result{}, err
	}
	sourceURL, fetchedAt, err := provenance(job, meta)
	if err != nil {
		return core.Result{}, err
	}
	events, err := decodeArray[legistarEvent](body)
	if err != nil {
		return core.Result{}, err
	}

	b := records.Builder{
		Source: Source, Dataset: DatasetAgendaEvent,
		SourceURL: sourceURL, ArtifactKey: key,
		FetchedAt: fetchedAt, SchemaVersion: c.cfg.SchemaVersion,
	}
	w, err := records.NewBatchWriter(deps.Store, records.BatchConfig{
		Source: Source, Dataset: DatasetAgendaEvent, Partition: fetchedAt,
		// Every page of every client lands in the fetch date's partition, so
		// the discriminator is what keeps them from overwriting each other.
		Discriminator: records.DiscriminatorFromKey(key),
	})
	if err != nil {
		return core.Result{}, err
	}
	defer func() { _ = w.Close(ctx) }()

	var next []core.Job
	// maxEventDate tracks the latest past-or-today meeting on this page.
	// Future meetings are deliberately excluded: the cursor means "everything
	// through this date is captured", and a placeholder meeting months ahead
	// says nothing of the sort. [Checkpoint.Advance] clamps again as
	// defence-in-depth.
	var maxEventDate time.Time
	today := deps.Clock.Now().UTC().Truncate(24 * time.Hour)
	skipped := 0
	for _, ev := range events {
		if ev.EventID == 0 {
			// A meeting with no id cannot be keyed, and a synthesised key
			// would duplicate on every replay.
			skipped++
			continue
		}
		date, hasDate := legistarDate(ev.EventDate)
		rec := AgendaEvent{
			Client: slug, ClientName: cl.Name, Jurisdiction: cl.Jurisdiction, State: cl.State,
			EventID:           ev.EventID,
			BodyID:            ev.EventBodyID,
			BodyName:          ev.EventBodyName,
			PrimaryBody:       cl.PrimaryBodyID != 0 && ev.EventBodyID == cl.PrimaryBodyID,
			MeetingTime:       strings.TrimSpace(ev.EventTime),
			Location:          strings.TrimSpace(ev.EventLocation),
			AgendaStatus:      strings.TrimSpace(ev.EventAgendaStatusName),
			MinutesStatus:     strings.TrimSpace(ev.EventMinutesStatusName),
			AgendaFileURL:     strings.TrimSpace(ev.EventAgendaFile),
			MinutesFileURL:    strings.TrimSpace(ev.EventMinutesFile),
			InSiteURL:         strings.TrimSpace(ev.EventInSiteURL),
			AgendaPublishedAt: legistarTime(ev.EventAgendaLastPublishedUTC),
			LastModifiedAt:    legistarTime(ev.EventLastModifiedUtc),
		}
		if hasDate {
			rec.MeetingDate = date.Format(CheckpointLayout)
			if !date.After(today) && date.After(maxEventDate) {
				maxEventDate = date
			}
		}
		env, err := b.Envelope([]string{slug, strconv.Itoa(ev.EventID)}, rec.LastModifiedAt, rec)
		if err != nil {
			return core.Result{}, err
		}
		if err := w.Write(ctx, env); err != nil {
			return core.Result{}, err
		}
		next = append(next, newJob(core.KindFetch, 5, map[string]string{
			ParamDoc:        RawItems,
			ParamClient:     slug,
			ParamEventID:    strconv.Itoa(ev.EventID),
			ParamEventDate:  rec.MeetingDate,
			ParamBodyName:   rec.BodyName,
			ParamAgendaFile: rec.AgendaFileURL,
			ParamSkip:       "0",
		}))
	}
	if skipped > 0 {
		logger(deps).Warn("counties: events with no EventId were skipped", "client", slug, "count", skipped)
	}

	// A full page means there may be more: follow with $skip. Comparing
	// against PageSize rather than probing an extra page costs one empty
	// request only when the total is an exact multiple.
	if len(events) >= c.cfg.PageSize {
		skip, err := paramInt(job, ParamSkip)
		if err != nil {
			return core.Result{}, err
		}
		next = append(next, newJob(core.KindFetch, 5, map[string]string{
			ParamDoc:    RawEvents,
			ParamClient: slug,
			ParamFrom:   job.Params[ParamFrom],
			ParamSkip:   strconv.Itoa(skip + c.cfg.PageSize),
		}))
	}

	if err := w.Close(ctx); err != nil {
		return core.Result{}, err
	}

	// Only now, with every record durably written, is it safe to move the
	// cursor. Advance clamps to today and never regresses, so pages parsed
	// out of order and placeholder meetings months ahead are both harmless.
	if !maxEventDate.IsZero() {
		cp, err := LoadCheckpoint(ctx, deps.State, slug)
		if err != nil {
			return core.Result{}, err
		}
		if advanced, changed := cp.Advance(maxEventDate, deps.Clock.Now()); changed {
			if err := SaveCheckpoint(ctx, deps.State, slug, advanced); err != nil {
				return core.Result{}, err
			}
		}
	}

	return core.Result{
		RecordKeys:  w.Keys(),
		RecordCount: w.Count(),
		NextJobs:    next,
		Notes:       fmt.Sprintf("legistar parse: %s, %d meetings", slug, w.Count()),
	}, nil
}

// parseItems turns a stored items page into agenda_item records and pages
// forward if the page was full. Live measurement is why the paging exists at
// all: Harris County event 1203 holds 1,395 items against the API's 1,000-row
// page cap.
func (c *Crawler) parseItems(ctx context.Context, job core.Job, deps core.Deps) (core.Result, error) {
	slug := strings.TrimSpace(job.Params[ParamClient])
	if _, ok := c.cfg.client(slug); !ok {
		return core.Result{}, fmt.Errorf("counties: %s: parse job names client %q, which is not in the catalog",
			NameLegistar, slug)
	}
	key := job.Params[ParamArtifactKey]
	if key == "" {
		return core.Result{}, fmt.Errorf("counties: %s: parse job has no %s param", NameLegistar, ParamArtifactKey)
	}
	eventID, err := paramInt(job, ParamEventID)
	if err != nil {
		return core.Result{}, err
	}
	body, meta, err := loadArtifact(ctx, deps.Store, key)
	if err != nil {
		return core.Result{}, err
	}
	sourceURL, fetchedAt, err := provenance(job, meta)
	if err != nil {
		return core.Result{}, err
	}
	items, err := decodeArray[legistarEventItem](body)
	if err != nil {
		return core.Result{}, err
	}

	b := records.Builder{
		Source: Source, Dataset: DatasetAgendaItem,
		SourceURL: sourceURL, ArtifactKey: key,
		FetchedAt: fetchedAt, SchemaVersion: c.cfg.SchemaVersion,
	}
	w, err := records.NewBatchWriter(deps.Store, records.BatchConfig{
		Source: Source, Dataset: DatasetAgendaItem, Partition: fetchedAt,
		Discriminator: records.DiscriminatorFromKey(key),
	})
	if err != nil {
		return core.Result{}, err
	}
	defer func() { _ = w.Close(ctx) }()

	tagged := 0
	skipped := 0
	for _, it := range items {
		if it.EventItemID == 0 {
			skipped++
			continue
		}
		rec := AgendaItem{
			Client:         slug,
			EventID:        eventID,
			EventItemID:    it.EventItemID,
			AgendaSequence: it.EventItemAgendaSequence,
			AgendaNumber:   strings.TrimSpace(it.EventItemAgendaNumber),
			Title:          strings.TrimSpace(it.EventItemTitle),
			AgendaNote:     strings.TrimSpace(it.EventItemAgendaNote),
			MinutesNote:    strings.TrimSpace(it.EventItemMinutesNote),
			MatterID:       it.EventItemMatterID,
			MatterFile:     strings.TrimSpace(it.EventItemMatterFile),
			MatterName:     strings.TrimSpace(it.EventItemMatterName),
			MatterType:     strings.TrimSpace(it.EventItemMatterType),
			MatterStatus:   strings.TrimSpace(it.EventItemMatterStatus),
			ActionName:     strings.TrimSpace(it.EventItemActionName),
			PassedFlagName: strings.TrimSpace(it.EventItemPassedFlagName),
			Consent:        it.EventItemConsent != 0,
			BodyName:       job.Params[ParamBodyName],
			MeetingDate:    job.Params[ParamEventDate],
			AgendaFileURL:  job.Params[ParamAgendaFile],
			LastModifiedAt: legistarTime(it.EventItemLastModifiedUtc),
		}
		rec.EnergySignals = DeriveEnergySignals(rec.Title, rec.AgendaNote, rec.MinutesNote, rec.MatterName)
		if rec.EnergySignals.Matched() {
			tagged++
		}
		env, err := b.Envelope(
			[]string{slug, strconv.Itoa(eventID), strconv.Itoa(it.EventItemID)},
			rec.LastModifiedAt, rec)
		if err != nil {
			return core.Result{}, err
		}
		if err := w.Write(ctx, env); err != nil {
			return core.Result{}, err
		}
	}
	if skipped > 0 {
		logger(deps).Warn("counties: items with no EventItemId were skipped",
			"client", slug, "event_id", eventID, "count", skipped)
	}

	var next []core.Job
	if len(items) >= c.cfg.PageSize {
		skip, err := paramInt(job, ParamSkip)
		if err != nil {
			return core.Result{}, err
		}
		next = append(next, newJob(core.KindFetch, 5, map[string]string{
			ParamDoc:        RawItems,
			ParamClient:     slug,
			ParamEventID:    job.Params[ParamEventID],
			ParamEventDate:  job.Params[ParamEventDate],
			ParamBodyName:   job.Params[ParamBodyName],
			ParamAgendaFile: job.Params[ParamAgendaFile],
			ParamSkip:       strconv.Itoa(skip + c.cfg.PageSize),
		}))
	}

	if err := w.Close(ctx); err != nil {
		return core.Result{}, err
	}
	return core.Result{
		RecordKeys:  w.Keys(),
		RecordCount: w.Count(),
		NextJobs:    next,
		Notes: fmt.Sprintf("legistar parse: %s event %d, %d items, %d energy-tagged",
			slug, eventID, w.Count(), tagged),
	}, nil
}

// paramInt reads a required non-negative integer job param.
func paramInt(job core.Job, key string) (int, error) {
	raw := strings.TrimSpace(job.Params[key])
	if raw == "" {
		return 0, fmt.Errorf("counties: %s: %s job has no %s param", NameLegistar, job.Kind, key)
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 0 {
		return 0, fmt.Errorf("counties: %s: %s job has bad %s param %q", NameLegistar, job.Kind, key, raw)
	}
	return n, nil
}
