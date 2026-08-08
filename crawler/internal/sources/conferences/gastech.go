package conferences

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/matt/energy-crawler/internal/core"
	"github.com/matt/energy-crawler/internal/parse/field"
	"github.com/matt/energy-crawler/internal/parse/records"
)

// GastechName is the registry key for the Gastech-family crawler.
const GastechName = "conferences.gastech"

// GastechPublisher is the [EventRecord.Publisher] value for this family and the
// first part of every natural key it emits.
const GastechPublisher = "gastech"

// DefaultGastechAgendaURL is the agenda endpoint. It is public, unauthenticated
// and serves an entire conference programme — sessions and their speakers — in
// one request, keyed by an eventName slug.
//
// Verified on 2026-08-06: HTTP 200, application/json, 2.2 MB, a top-level JSON
// ARRAY of 175 session objects for gastech-2026.
const DefaultGastechAgendaURL = "https://conferenceapiagenda.s.cmshelp.dk/AgendaList/GetAllAgendaDataAllGastech"

// GastechHost is the rate-limit host for the agenda endpoint. Exported so the
// CLI and the Terraform queue configuration name the same string.
const GastechHost = "conferenceapiagenda.s.cmshelp.dk"

// GastechEvent is one configured conference edition.
//
// The event list is configuration, not logic: the endpoint is a single URL with
// a slug parameter, and adding next year's edition must be a config change
// rather than a code change. Venue, City and Country are configured because the
// API publishes none of them; they are left empty rather than guessed.
type GastechEvent struct {
	// Slug is the eventName parameter, e.g. "gastech-2026". Required.
	Slug string
	// Name is the human name of the edition. Defaults to Slug.
	Name string
	// Organiser is the company running it.
	Organiser string
	// Venue, City and Country locate it, from configuration only.
	Venue, City, Country string
	// Verified records whether the slug was confirmed to resolve live, and on
	// what date. An unverified slug is still crawled; the flag exists so a run
	// that returns nothing for it is diagnosable.
	Verified string
}

// DefaultGastechEvents are the slugs confirmed to resolve on 2026-08-06, with
// the session and speaker-row counts observed. All five are served by the one
// endpoint.
//
//	gastech-2026    175 sessions,  552 speaker rows
//	gastech-2025    171 sessions,  681 speaker rows
//	egypes-2026      94 sessions,  281 speaker rows
//	aixenergy-2026   34 sessions,   91 speaker rows
//	adipec-2025       7 sessions,   42 speaker rows
//
// adipec-2025 resolves but serves only a fragment of what was a far larger
// programme, so treat its coverage as partial rather than as the whole event.
var DefaultGastechEvents = []GastechEvent{
	{Slug: "gastech-2026", Name: "Gastech 2026", Organiser: "dmg::events", Verified: VerificationDate},
	{Slug: "gastech-2025", Name: "Gastech 2025", Organiser: "dmg::events", Verified: VerificationDate},
	{Slug: "egypes-2026", Name: "EGYPES 2026", Organiser: "dmg::events", Country: "Egypt", Verified: VerificationDate},
	{Slug: "aixenergy-2026", Name: "AixEnergy 2026", Organiser: "dmg::events", Verified: VerificationDate},
	{Slug: "adipec-2025", Name: "ADIPEC 2025", Organiser: "dmg::events", Country: "United Arab Emirates", Verified: VerificationDate},
}

// GastechConfig configures [GastechCrawler]. The zero value is usable and
// crawls [DefaultGastechEvents].
type GastechConfig struct {
	// AgendaURL overrides [DefaultGastechAgendaURL]. Tests point it at an
	// httptest server.
	AgendaURL string
	// Events are the editions to crawl. Nil means [DefaultGastechEvents].
	Events []GastechEvent
	// IncludeHidden emits sessions the publisher flagged hideSession=True.
	// Default false: a hidden session is one the organiser has pulled from the
	// public programme, and republishing it is not our call.
	IncludeHidden bool
	// SchemaVersion is stamped on every emitted envelope. Zero means
	// [SchemaVersion].
	SchemaVersion int
}

// withDefaults returns a copy of cfg with every unset field filled in.
func (c GastechConfig) withDefaults() GastechConfig {
	if c.AgendaURL == "" {
		c.AgendaURL = DefaultGastechAgendaURL
	}
	if len(c.Events) == 0 {
		c.Events = slices.Clone(DefaultGastechEvents)
	} else {
		c.Events = slices.Clone(c.Events)
	}
	for i := range c.Events {
		if c.Events[i].Name == "" {
			c.Events[i].Name = c.Events[i].Slug
		}
	}
	if c.SchemaVersion <= 0 {
		c.SchemaVersion = SchemaVersion
	}
	return c
}

// event returns the configured event with the given slug.
func (c GastechConfig) event(slug string) (GastechEvent, bool) {
	for _, e := range c.Events {
		if e.Slug == slug {
			return e, true
		}
	}
	return GastechEvent{}, false
}

// GastechCrawler fetches and parses the dmg::events conference agenda API. It
// implements [core.Crawler] and is safe for concurrent use.
//
// The endpoint hands over sessions and speakers together, so no second request
// and no per-speaker page fetch is needed — one request yields a whole
// conference. In particular linkedinLink is present on the nested speaker rows,
// which removes the need for the separate speakers endpoint prior research
// pointed at and which turns out to be robots-disallowed anyway (see
// [KnownUnavailable]).
type GastechCrawler struct {
	cfg GastechConfig
}

// NewGastech returns a Gastech-family crawler. Registration is left to the
// caller so the CLI and the Lambda handler wire it explicitly rather than
// through an init() side effect.
func NewGastech(cfg GastechConfig) *GastechCrawler {
	return &GastechCrawler{cfg: cfg.withDefaults()}
}

// compile-time assertion that the contract is satisfied.
var _ core.Crawler = (*GastechCrawler)(nil)

// Name returns the registry key, [GastechName].
func (c *GastechCrawler) Name() string { return GastechName }

// Config returns the effective configuration, defaults applied.
func (c *GastechCrawler) Config() GastechConfig { return c.cfg }

// RobotsRestricted reports false: conferenceapiagenda.s.cmshelp.dk served no
// robots.txt at all (HTTP 404) when verified on 2026-08-06, which RFC 9309
// §2.3.1.3 treats as unrestricted. Declared explicitly rather than left to the
// interface's default so the posture is a recorded answer, not an omission.
func (c *GastechCrawler) RobotsRestricted() bool { return false }

// Seeds returns one discover job, which fans out into one fetch per configured
// event.
func (c *GastechCrawler) Seeds() []core.Job {
	return []core.Job{{
		Source:   GastechName,
		Kind:     core.KindDiscover,
		Priority: 5,
	}}
}

// AgendaURL returns the fetch URL for one event slug.
func (c *GastechCrawler) AgendaURL(slug string) (string, error) {
	u, err := url.Parse(c.cfg.AgendaURL)
	if err != nil {
		return "", fmt.Errorf("conferences: %s: bad agenda URL %q: %w", GastechName, c.cfg.AgendaURL, err)
	}
	q := u.Query()
	q.Set("eventName", slug)
	u.RawQuery = q.Encode()
	return u.String(), nil
}

// Handle executes one job.
//
//	discover → one fetch job per configured event slug
//	fetch    → GET one event's whole agenda, store it verbatim, enqueue a parse
//	parse    → decode the stored agenda into event, session and speaker records
//
// Handle is idempotent: a re-run stores the same content-addressed key and
// emits the same RecordIDs into the same part keys.
func (c *GastechCrawler) Handle(ctx context.Context, job core.Job, deps core.Deps) (core.Result, error) {
	switch job.Kind {
	case core.KindDiscover:
		return c.discover(job)
	case core.KindFetch:
		return c.fetch(ctx, job, deps)
	case core.KindParse:
		return c.parse(ctx, job, deps)
	default:
		return core.Result{}, fmt.Errorf("conferences: %s: unsupported job kind %q", GastechName, job.Kind)
	}
}

// discover fans out one fetch job per configured event. A job naming a single
// event narrows it to that one, which is what makes a targeted re-crawl cheap.
func (c *GastechCrawler) discover(job core.Job) (core.Result, error) {
	events := c.cfg.Events
	if slug := strings.TrimSpace(job.Params[ParamEvent]); slug != "" {
		e, ok := c.cfg.event(slug)
		if !ok {
			return core.Result{}, fmt.Errorf("conferences: %s: discover names event %q, which is not configured",
				GastechName, slug)
		}
		events = []GastechEvent{e}
	}
	jobs := make([]core.Job, 0, len(events))
	for _, e := range events {
		jobs = append(jobs, core.Job{
			Source: GastechName,
			Kind:   core.KindFetch,
			Params: map[string]string{ParamEvent: e.Slug},
		})
	}
	return core.Result{
		NextJobs: jobs,
		Notes:    fmt.Sprintf("gastech discover: %d event(s)", len(jobs)),
	}, nil
}

// fetch retrieves one event's agenda and stores it verbatim.
//
// The response is decoded far enough to confirm it is an array and to count the
// sessions, and no further: parsing belongs to the parse job, against bytes
// already on disk, so a parser fix never costs the publisher another 2.2 MB.
func (c *GastechCrawler) fetch(ctx context.Context, job core.Job, deps core.Deps) (core.Result, error) {
	log := logger(deps)
	slug := strings.TrimSpace(job.Params[ParamEvent])
	if slug == "" {
		return core.Result{}, fmt.Errorf("conferences: %s: fetch job has no %s param", GastechName, ParamEvent)
	}
	if deps.HTTP == nil {
		return core.Result{}, fmt.Errorf("conferences: %s: nil HTTP client", GastechName)
	}

	target, err := c.AgendaURL(slug)
	if err != nil {
		return core.Result{}, err
	}
	resp, err := deps.HTTP.Do(ctx, core.Request{
		Method: "GET",
		URL:    target,
		// The agenda changes as the programme firms up, so a conditional
		// request is worth having: a 304 on an unchanged edition is the common
		// case once an event is in the past.
		ConditionalKey: GastechName + ":" + slug,
	})
	if err != nil {
		return core.Result{}, fmt.Errorf("conferences: %s: fetch %s: %w", GastechName, slug, err)
	}

	fetchedAt := resp.FetchedAt
	if fetchedAt.IsZero() {
		fetchedAt = now(deps)
	}
	if fetchedAt.IsZero() {
		return core.Result{}, fmt.Errorf("conferences: %s: fetch needs a clock or a response timestamp", GastechName)
	}

	// A 304 with no body is a genuine no-op and must not be stored: writing an
	// empty artifact would give the parse job nothing to read and would look
	// like an event that lost its programme.
	if resp.NotModified && len(resp.Body) == 0 {
		return core.Result{NotModified: true, Notes: fmt.Sprintf("gastech fetch: %s unchanged (304)", slug)}, nil
	}

	agenda, err := DecodeAgenda(resp.Body)
	if err != nil {
		// An empty agenda is a real answer for an edition whose programme is
		// not yet published. Report it as a no-op rather than a failure, so a
		// scheduled run does not alarm every night until the programme lands.
		if errors.Is(err, ErrEmptyAgenda) {
			// The Verified date earns its keep here: an unverified slug that
			// returns nothing is a configuration question, and a verified one
			// that returns nothing is a change at the publisher. They call for
			// different reactions, so the log distinguishes them.
			ev, _ := c.cfg.event(slug)
			log.Warn("gastech agenda is empty", "event", slug, "url", resp.FinalURL,
				"slug_verified_on", orUnverified(ev.Verified))
			return core.Result{NotModified: true, Notes: fmt.Sprintf("gastech fetch: %s published no sessions", slug)}, nil
		}
		return core.Result{}, fmt.Errorf("conferences: %s: %s: %w", GastechName, slug, err)
	}

	key := artifactKey(RawAgenda, fetchedAt, resp.Body, "gastech-"+slug+".json")
	meta := map[string]string{
		MetaSourceURL: resp.FinalURL,
		MetaFetchedAt: fetchedAt.UTC().Format(time.RFC3339),
		MetaDataset:   RawAgenda,
		MetaEvent:     slug,
	}
	existed, err := storeArtifact(ctx, deps.Store, key, resp.Body, meta)
	if err != nil {
		return core.Result{}, err
	}
	log.Debug("gastech agenda fetched", "event", slug, "sessions", len(agenda.Sessions),
		"speaker_rows", agenda.SpeakerRows, "bytes", len(resp.Body), "cached", existed)

	return core.Result{
		ArtifactKeys: []string{key},
		NotModified:  existed,
		NextJobs: []core.Job{{
			Source: GastechName,
			Kind:   core.KindParse,
			Params: map[string]string{
				ParamArtifactKey: key,
				ParamEvent:       slug,
				ParamSourceURL:   resp.FinalURL,
				ParamFetchedAt:   meta[MetaFetchedAt],
			},
			EnqueuedAt: fetchedAt,
		}},
		Notes: fmt.Sprintf("gastech fetch: %s, %d sessions, %d speaker rows, %d bytes",
			slug, len(agenda.Sessions), agenda.SpeakerRows, len(resp.Body)),
	}, nil
}

// parse decodes a stored agenda into records.
func (c *GastechCrawler) parse(ctx context.Context, job core.Job, deps core.Deps) (core.Result, error) {
	key := strings.TrimSpace(job.Params[ParamArtifactKey])
	if key == "" {
		return core.Result{}, fmt.Errorf("conferences: %s: parse job has no %s param", GastechName, ParamArtifactKey)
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
	ev, ok := c.cfg.event(slug)
	if !ok {
		// An artifact for an unconfigured slug is still parseable; the config
		// only supplies venue metadata the API does not publish.
		ev = GastechEvent{Slug: slug, Name: slug}
	}

	return ParseAgenda(ctx, body, AgendaParseOptions{
		Store:         deps.Store,
		Log:           logger(deps),
		Event:         ev,
		SourceURL:     sourceURL,
		ArtifactKey:   key,
		FetchedAt:     fetchedAt,
		IncludeHidden: c.cfg.IncludeHidden,
		SchemaVersion: c.cfg.SchemaVersion,
	})
}

// AgendaParseOptions carries everything [ParseAgenda] needs beyond the bytes.
type AgendaParseOptions struct {
	// Store receives the emitted record batches.
	Store core.ObjectStore
	// Log receives coverage warnings.
	Log core.Logger
	// Event supplies the slug and the configured metadata the API does not
	// publish. An empty Slug is taken from the payload.
	Event GastechEvent
	// SourceURL and ArtifactKey are stamped on every envelope. ArtifactKey is
	// also what discriminates the record part keys, so it must not be empty.
	SourceURL, ArtifactKey string
	// FetchedAt is the provenance timestamp and the dt= partition.
	FetchedAt time.Time
	// IncludeHidden emits sessions flagged hideSession=True.
	IncludeHidden bool
	// SchemaVersion is stamped on every envelope. Zero means [SchemaVersion].
	SchemaVersion int
}

// ErrNoArtifactKey is returned when a parse is asked to write records without
// naming the artifact they came from.
//
// It is refused rather than defaulted because the artifact key is what
// discriminates the record part keys. An empty one reverts to the
// undiscriminated part-NNNN layout, where two parse jobs sharing a
// (source, dataset, dt=) partition silently overwrite each other — the failure
// that destroyed 2,200 records once already. Every Gastech run writes several
// events into one partition, so this package is exactly the shape that bug
// takes.
var ErrNoArtifactKey = errors.New("conferences: ArtifactKey is required (it discriminates the record part keys)")

// ParseAgenda decodes a stored agenda and writes event, session and speaker
// records.
//
// ObservedAt comes from the publisher's own timestamps, never from the fetch
// time: a session's updatedAt, a speaker's latest session updatedAt, and the
// event's latest session updatedAt. A session the publisher has never stamped
// gets a zero ObservedAt, which is the honest answer.
func ParseAgenda(ctx context.Context, body []byte, opt AgendaParseOptions) (core.Result, error) {
	if opt.Log == nil {
		opt.Log = nopLogger{}
	}
	if strings.TrimSpace(opt.ArtifactKey) == "" {
		return core.Result{}, ErrNoArtifactKey
	}
	agenda, err := DecodeAgenda(body)
	if err != nil {
		return core.Result{}, err
	}

	slug := opt.Event.Slug
	if slug == "" {
		slug = agenda.EventSlug
	}
	if slug == "" {
		return core.Result{}, fmt.Errorf("conferences: %s: agenda names no event and none was configured", GastechName)
	}

	sessions, speakers, summary := buildAgendaRecords(agenda, slug, opt)

	w, err := newTripleWriter(opt.Store, opt.FetchedAt, opt.ArtifactKey, map[string]string{
		MetaEvent:     slug,
		MetaSourceURL: opt.SourceURL,
	})
	if err != nil {
		return core.Result{}, err
	}
	defer w.close(ctx)

	b := records.Builder{
		Source:        Source,
		SourceURL:     opt.SourceURL,
		ArtifactKey:   opt.ArtifactKey,
		FetchedAt:     opt.FetchedAt,
		SchemaVersion: opt.SchemaVersion,
	}

	evRec := summary.event(opt.Event, agenda, slug, opt.SourceURL)
	if err := w.write(ctx, DatasetEvent, b, []string{GastechPublisher, slug}, summary.latest, evRec); err != nil {
		return core.Result{}, err
	}
	for _, s := range sessions {
		if err := w.write(ctx, DatasetSession, b,
			[]string{GastechPublisher, slug, s.SessionID}, s.UpdatedAt, s); err != nil {
			return core.Result{}, err
		}
	}
	for _, s := range speakers {
		if err := w.write(ctx, DatasetSpeaker, b,
			[]string{GastechPublisher, slug, s.SpeakerID}, s.UpdatedAt, s); err != nil {
			return core.Result{}, err
		}
	}
	if err := w.close(ctx); err != nil {
		return core.Result{}, err
	}

	if agenda.SpeakerRows > 0 && summary.withLinkedIn == 0 {
		opt.Log.Warn("gastech: linkedinLink empty on every speaker row — the profile join is inert for this event",
			"event", slug, "speaker_rows", agenda.SpeakerRows)
	}
	if summary.skippedHidden > 0 {
		opt.Log.Info("gastech: sessions withheld by the publisher were skipped",
			"event", slug, "hidden", summary.skippedHidden)
	}
	if summary.skippedUnkeyed > 0 {
		opt.Log.Warn("gastech: sessions with no identifier were skipped; they cannot be keyed and a "+
			"synthesised key would duplicate on every replay",
			"event", slug, "count", summary.skippedUnkeyed)
	}
	if summary.badTimes > 0 {
		opt.Log.Warn("gastech: unparseable session timestamps", "event", slug, "count", summary.badTimes)
	}

	return core.Result{
		RecordKeys:  w.keys(),
		RecordCount: w.count(),
		Notes: fmt.Sprintf("gastech parse: %s, %d sessions, %d speakers (%d appearances), %d with LinkedIn"+
			", %d hidden, %d unkeyed, %d with unreadable times",
			slug, len(sessions), len(speakers), agenda.SpeakerRows, summary.withLinkedIn,
			summary.skippedHidden, summary.skippedUnkeyed, summary.badTimes),
	}, nil
}

// agendaSummary accumulates the facts the event record and the log lines need.
type agendaSummary struct {
	earliest, latest time.Time
	firstStart       time.Time
	lastEnd          time.Time
	rooms            []string
	tracks           []string
	withLinkedIn     int
	skippedHidden    int
	skippedUnkeyed   int
	badTimes         int
	sessionCount     int
	speakerCount     int
}

// event builds the edition record from the configured metadata and the
// aggregates.
func (s agendaSummary) event(cfg GastechEvent, agenda Agenda, slug, sourceURL string) EventRecord {
	name := cfg.Name
	if name == "" {
		name = slug
	}
	return EventRecord{
		Publisher:    GastechPublisher,
		Slug:         slug,
		EventID:      agenda.EventID,
		Name:         name,
		Organiser:    cfg.Organiser,
		Venue:        cfg.Venue,
		City:         cfg.City,
		Country:      cfg.Country,
		StartsAt:     s.firstStart,
		EndsAt:       s.lastEnd,
		TimeBasis:    TimeBasisLocalWallClock,
		SessionCount: s.sessionCount,
		SpeakerCount: s.speakerCount,
		Rooms:        s.rooms,
		Tracks:       s.tracks,
		URL:          sourceURL,
		DatesDerived: true,
	}
}

// buildAgendaRecords turns a decoded agenda into the session and speaker rows,
// de-duplicating speakers by apiId across the sessions they appear in.
func buildAgendaRecords(agenda Agenda, slug string, opt AgendaParseOptions) ([]SessionRecord, []SpeakerRecord, agendaSummary) {
	var sum agendaSummary
	sessions := make([]SessionRecord, 0, len(agenda.Sessions))

	// Speakers are accumulated by id rather than appended per appearance: the
	// same person appears in several sessions and the dataset is one row per
	// person per event.
	byID := map[string]*SpeakerRecord{}
	var order []string
	roomSet := map[string]struct{}{}
	trackSet := map[string]struct{}{}

	for _, s := range agenda.Sessions {
		if s.hidden() && !opt.IncludeHidden {
			sum.skippedHidden++
			continue
		}
		id := s.sessionID()
		if id == "" {
			// A session with no identifier at all cannot be keyed, and emitting
			// it under a synthesised key would duplicate on every replay.
			sum.skippedUnkeyed++
			opt.Log.Warn("gastech: session has no identifier, skipped", "event", slug, "title", s.Title)
			continue
		}

		start, errStart := ParseAgendaTime(s.StartDateTime)
		end, errEnd := ParseAgendaTime(s.EndDateTime)
		if errStart != nil || errEnd != nil {
			sum.badTimes++
			opt.Log.Warn("gastech: unparseable session time", "event", slug, "session", id,
				"start", s.StartDateTime, "end", s.EndDateTime)
		}

		tracks := s.tracks()
		title := field.Norm(s.Title)
		abstract := s.abstract()
		rec := SessionRecord{
			Publisher:    GastechPublisher,
			EventSlug:    slug,
			SessionID:    id,
			Title:        title,
			Abstract:     abstract,
			StartsAt:     start,
			EndsAt:       end,
			TimeBasis:    TimeBasisLocalWallClock,
			Room:         field.Norm(s.Room),
			SessionType:  field.Norm(s.Type),
			Tracks:       tracks,
			TopicSignals: DeriveTopicSignals(append([]string{title, abstract}, tracks...)...),
			UpdatedAt:    s.observedAt(),
		}
		if rec.Room != "" {
			roomSet[rec.Room] = struct{}{}
		}
		for _, t := range tracks {
			trackSet[t] = struct{}{}
		}

		for _, u := range s.User {
			sid := u.speakerID()
			if sid == "" {
				continue
			}
			rec.SpeakerIDs = append(rec.SpeakerIDs, sid)

			sp, seen := byID[sid]
			if !seen {
				sp = newSpeakerFromAgenda(u, slug)
				byID[sid] = sp
				order = append(order, sid)
				if sp.LinkedInURL != "" {
					sum.withLinkedIn++
				}
			}
			sp.Sessions = append(sp.Sessions, SpeakerAppearance{
				SessionID: id,
				Title:     title,
				StartsAt:  start,
				Room:      rec.Room,
				Moderator: u.IsModerator,
			})
			if u.IsModerator {
				sp.Moderator = true
			}
			if rec.UpdatedAt.After(sp.UpdatedAt) {
				sp.UpdatedAt = rec.UpdatedAt
			}
		}
		rec.SpeakerCount = len(rec.SpeakerIDs)
		sessions = append(sessions, rec)

		if !rec.UpdatedAt.IsZero() {
			if sum.latest.IsZero() || rec.UpdatedAt.After(sum.latest) {
				sum.latest = rec.UpdatedAt
			}
			if sum.earliest.IsZero() || rec.UpdatedAt.Before(sum.earliest) {
				sum.earliest = rec.UpdatedAt
			}
		}
		if !start.IsZero() && (sum.firstStart.IsZero() || start.Before(sum.firstStart)) {
			sum.firstStart = start
		}
		if !end.IsZero() && (sum.lastEnd.IsZero() || end.After(sum.lastEnd)) {
			sum.lastEnd = end
		}
	}

	speakers := make([]SpeakerRecord, 0, len(order))
	for _, id := range order {
		sp := byID[id]
		// Deterministic ordering: a map iteration would change the appearance
		// order between runs and with it the content hash, making every replay
		// look like a change.
		slices.SortStableFunc(sp.Sessions, func(a, b SpeakerAppearance) int {
			if !a.StartsAt.Equal(b.StartsAt) {
				return a.StartsAt.Compare(b.StartsAt)
			}
			return strings.Compare(a.SessionID, b.SessionID)
		})
		sp.SessionCount = len(sp.Sessions)
		speakers = append(speakers, *sp)
	}

	sum.rooms = sortedKeys(roomSet)
	sum.tracks = sortedKeys(trackSet)
	sum.sessionCount = len(sessions)
	sum.speakerCount = len(speakers)
	return sessions, speakers, sum
}

// newSpeakerFromAgenda builds a speaker row from one nested user object.
func newSpeakerFromAgenda(u agendaUser, slug string) *SpeakerRecord {
	return &SpeakerRecord{
		Publisher:      GastechPublisher,
		EventSlug:      slug,
		SpeakerID:      u.speakerID(),
		Name:           field.Norm(u.Name),
		FirstName:      field.Norm(u.FirstName),
		LastName:       field.Norm(u.LastName),
		Salutation:     field.Norm(u.Salutation),
		JobTitle:       field.Norm(u.JobTitle),
		Company:        field.Norm(u.Company),
		Country:        field.Norm(u.Country),
		CompanyCountry: field.Norm(u.CompanyCountry),
		Bio:            StripHTML(u.Biography),
		AvatarURL:      field.Norm(u.Avatar),
		CompanyLogoURL: field.Norm(u.CompanyLogo),
		LinkedInURL:    NormaliseLinkedIn(u.LinkedinLink),
	}
}

// orUnverified renders a Verified date for a log line, naming the absence
// explicitly rather than emitting an empty string a reader has to interpret.
func orUnverified(verified string) string {
	if verified == "" {
		return "never (configured on inference, not a live check)"
	}
	return verified
}

// sortedKeys returns a set's members, sorted, or nil when empty.
func sortedKeys(m map[string]struct{}) []string {
	if len(m) == 0 {
		return nil
	}
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}
