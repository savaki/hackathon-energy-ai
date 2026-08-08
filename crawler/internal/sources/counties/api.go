package counties

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/matt/energy-crawler/internal/core"
)

// DefaultBaseURL is the Granicus Legistar Web API origin. A field on the
// config so tests can point at an httptest server.
const DefaultBaseURL = "https://webapi.legistar.com"

// APIHost is the rate-limit host, exported so the CLI and queue configuration
// name the same string. One host serves every client.
const APIHost = "webapi.legistar.com"

// MaxPageSize is the largest page the API serves. Verified live on
// 2026-08-08: an EventItems request without $top returned exactly 1000 rows
// for an event that holds 1,395, so an un-paged fetch silently truncates.
// Every listing request in this package therefore sends $top and follows with
// $skip while pages come back full.
const MaxPageSize = 1000

// Raw-artifact dataset prefixes under raw/counties/.
const (
	// RawEvents holds one page of a client's Events listing.
	RawEvents = "events"
	// RawItems holds one page of one event's EventItems listing.
	RawItems = "items"
)

// Job parameter keys — the only contract between a discover job and the fetch
// and parse jobs it fans out into.
const (
	// ParamClient carries the catalog client slug.
	ParamClient = "client"
	// ParamDoc says which listing a fetch job targets: [RawEvents] or
	// [RawItems].
	ParamDoc = "doc"
	// ParamFrom carries the window start as YYYY-MM-DD.
	ParamFrom = "from"
	// ParamSkip carries the OData $skip offset as a decimal string.
	ParamSkip = "skip"
	// ParamEventID carries the EventId an items fetch targets.
	ParamEventID = "event_id"
	// ParamEventDate, ParamBodyName and ParamAgendaFile denormalise the parent
	// meeting onto an items job so the item parse can stamp them without
	// re-reading the events artifact.
	ParamEventDate  = "event_date"
	ParamBodyName   = "body_name"
	ParamAgendaFile = "agenda_file"
	// ParamArtifactKey names the stored artifact a parse job reads.
	ParamArtifactKey = "artifact_key"
	// ParamSourceURL and ParamFetchedAt let a replay override stored metadata.
	ParamSourceURL = "source_url"
	ParamFetchedAt = "fetched_at"
)

// Metadata keys written alongside a raw artifact, mirroring the params.
const (
	MetaSourceURL = "source_url"
	MetaFetchedAt = "fetched_at"
	MetaClient    = "client"
	MetaDoc       = "doc"
)

// legistarEvent is the wire shape of one /v1/{client}/Events row, verified
// live against harriscountytx on 2026-08-08. Fields the crawler does not emit
// are omitted; encoding/json ignores them on decode.
type legistarEvent struct {
	EventID                     int    `json:"EventId"`
	EventLastModifiedUtc        string `json:"EventLastModifiedUtc"`
	EventBodyID                 int    `json:"EventBodyId"`
	EventBodyName               string `json:"EventBodyName"`
	EventDate                   string `json:"EventDate"` // "2025-06-12T00:00:00", zone-less
	EventTime                   string `json:"EventTime"` // "10:00 AM", zone-less
	EventAgendaStatusName       string `json:"EventAgendaStatusName"`
	EventMinutesStatusName      string `json:"EventMinutesStatusName"`
	EventLocation               string `json:"EventLocation"`
	EventAgendaFile             string `json:"EventAgendaFile"`
	EventMinutesFile            string `json:"EventMinutesFile"`
	EventAgendaLastPublishedUTC string `json:"EventAgendaLastPublishedUTC"`
	EventInSiteURL              string `json:"EventInSiteURL"`
}

// legistarEventItem is the wire shape of one
// /v1/{client}/Events/{id}/EventItems row, verified live on 2026-08-08.
// AgendaNote and MinutesNote are only populated when the request asks for
// them; [Crawler.itemsURL] always does.
type legistarEventItem struct {
	EventItemID              int    `json:"EventItemId"`
	EventItemLastModifiedUtc string `json:"EventItemLastModifiedUtc"`
	EventItemEventID         int    `json:"EventItemEventId"`
	EventItemAgendaSequence  int    `json:"EventItemAgendaSequence"`
	EventItemAgendaNumber    string `json:"EventItemAgendaNumber"`
	EventItemAgendaNote      string `json:"EventItemAgendaNote"`
	EventItemMinutesNote     string `json:"EventItemMinutesNote"`
	EventItemActionName      string `json:"EventItemActionName"`
	EventItemPassedFlagName  string `json:"EventItemPassedFlagName"`
	EventItemTitle           string `json:"EventItemTitle"`
	EventItemConsent         int    `json:"EventItemConsent"`
	EventItemMatterID        int    `json:"EventItemMatterId"`
	EventItemMatterFile      string `json:"EventItemMatterFile"`
	EventItemMatterName      string `json:"EventItemMatterName"`
	EventItemMatterType      string `json:"EventItemMatterType"`
	EventItemMatterStatus    string `json:"EventItemMatterStatus"`
}

// legistarTimeLayout parses the API's zone-less UTC stamps
// ("2025-06-05T21:40:21.827"). Go accepts the fractional second on parse even
// though the layout omits it.
const legistarTimeLayout = "2006-01-02T15:04:05"

// legistarTime parses an API timestamp as UTC. The *LastModifiedUtc and
// *PublishedUTC fields carry no offset but declare UTC in their names; taking
// them at their word is the only reading the API offers. Empty or malformed
// input yields the zero time — the honest answer for "the source never
// stamped this".
func legistarTime(s string) time.Time {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}
	}
	t, err := time.Parse(legistarTimeLayout, s)
	if err != nil {
		return time.Time{}
	}
	return t.UTC()
}

// legistarDate reduces an EventDate ("2025-06-12T00:00:00") to its date part.
// The time part is always midnight and meaningless — the real start time lives
// in EventTime as a wall-clock string — so only the date survives.
func legistarDate(s string) (time.Time, bool) {
	t := legistarTime(s)
	if t.IsZero() {
		return time.Time{}, false
	}
	return t.Truncate(24 * time.Hour), true
}

// eventsURL builds one page of a client's Events listing, filtered to
// meetings on or after from and ordered stably for $skip paging.
//
// The $filter uses the OData 3 datetime literal (EventDate ge
// datetime'2026-07-09') — verified live; the bare ISO string form some OData 4
// services take is not this API. $orderby includes EventId as a tiebreak so
// two meetings on one date cannot swap across a page boundary between
// requests.
func eventsURL(baseURL, client string, from time.Time, top, skip int) string {
	v := url.Values{}
	v.Set("$filter", fmt.Sprintf("EventDate ge datetime'%s'", from.Format(CheckpointLayout)))
	v.Set("$orderby", "EventDate,EventId")
	v.Set("$top", fmt.Sprint(top))
	if skip > 0 {
		v.Set("$skip", fmt.Sprint(skip))
	}
	return fmt.Sprintf("%s/v1/%s/Events?%s", strings.TrimSuffix(baseURL, "/"), url.PathEscape(client), v.Encode())
}

// itemsURL builds one page of one event's EventItems listing. AgendaNote=1 and
// MinutesNote=1 ask for the clerk's annotations, which are omitted otherwise;
// $orderby=EventItemId keeps $skip paging stable.
func itemsURL(baseURL, client string, eventID, top, skip int) string {
	v := url.Values{}
	v.Set("AgendaNote", "1")
	v.Set("MinutesNote", "1")
	v.Set("$orderby", "EventItemId")
	v.Set("$top", fmt.Sprint(top))
	if skip > 0 {
		v.Set("$skip", fmt.Sprint(skip))
	}
	return fmt.Sprintf("%s/v1/%s/Events/%d/EventItems?%s",
		strings.TrimSuffix(baseURL, "/"), url.PathEscape(client), eventID, v.Encode())
}

// decodeArray decodes an API response that must be a JSON array. The API
// reports errors as a JSON *object* with a Message field and HTTP 500 — the
// unknown-client case — so "not an array" is decoded far enough to surface
// that message instead of a bare syntax error.
func decodeArray[T any](body []byte) ([]T, error) {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 {
		return nil, fmt.Errorf("counties: empty response body")
	}
	if trimmed[0] == '{' {
		var e struct {
			Message          string `json:"Message"`
			ExceptionMessage string `json:"ExceptionMessage"`
		}
		if err := json.Unmarshal(trimmed, &e); err == nil && (e.Message != "" || e.ExceptionMessage != "") {
			return nil, fmt.Errorf("counties: API error: %s %s", e.Message, e.ExceptionMessage)
		}
		return nil, fmt.Errorf("counties: expected a JSON array, got an object")
	}
	var out []T
	if err := json.Unmarshal(trimmed, &out); err != nil {
		return nil, fmt.Errorf("counties: decoding response: %w", err)
	}
	return out, nil
}

// artifactKey builds a content-addressed raw key in the layout
// docs/ARCHITECTURE.md fixes for every source:
//
//	raw/{source}/{dataset}/{yyyy}/{mm}/{dd}/{sha256[:12]}-{name}
//
// Hashing the body means re-fetching unchanged bytes rewrites the same key
// instead of accumulating duplicates — which matters here, because future
// meetings are re-fetched on every run until they happen.
func artifactKey(dataset string, fetchedAt time.Time, body []byte, name string) string {
	sum := sha256.Sum256(body)
	return fmt.Sprintf("raw/%s/%s/%s/%s-%s",
		Source, dataset, fetchedAt.UTC().Format("2006/01/02"),
		hex.EncodeToString(sum[:])[:12], name)
}

// storeArtifact writes fetched bytes verbatim with provenance metadata,
// reporting whether the object already existed so a re-fetch of unchanged
// bytes is visible as a no-op.
func storeArtifact(ctx context.Context, store core.ObjectStore, key string, body []byte, meta map[string]string) (existed bool, err error) {
	if store == nil {
		return false, fmt.Errorf("counties: nil object store")
	}
	existed, err = store.Exists(ctx, key)
	if err != nil {
		return false, fmt.Errorf("counties: stat artifact %s: %w", key, err)
	}
	if existed {
		return true, nil
	}
	if err := store.Put(ctx, key, bytes.NewReader(body), meta); err != nil {
		return false, fmt.Errorf("counties: store artifact %s: %w", key, err)
	}
	return false, nil
}

// loadArtifact reads a stored artifact and its provenance metadata. The
// metadata map is never nil on success.
func loadArtifact(ctx context.Context, store core.ObjectStore, key string) ([]byte, map[string]string, error) {
	if store == nil {
		return nil, nil, fmt.Errorf("counties: nil object store")
	}
	rc, err := store.Get(ctx, key)
	if err != nil {
		return nil, nil, fmt.Errorf("counties: read artifact %s: %w", key, err)
	}
	defer func() { _ = rc.Close() }()
	body, err := io.ReadAll(rc)
	if err != nil {
		return nil, nil, fmt.Errorf("counties: read artifact %s: %w", key, err)
	}
	meta, err := store.Meta(ctx, key)
	if err != nil {
		return nil, nil, fmt.Errorf("counties: read artifact metadata %s: %w", key, err)
	}
	if meta == nil {
		meta = map[string]string{}
	}
	return body, meta, nil
}

// provenance recovers the SourceURL and FetchedAt a parse job must stamp on
// every record. Job params win over stored metadata so a replay can override.
func provenance(job core.Job, meta map[string]string) (sourceURL string, fetchedAt time.Time, err error) {
	sourceURL = pickParam(job, meta, ParamSourceURL)
	if sourceURL == "" {
		return "", time.Time{}, fmt.Errorf("counties: artifact %q has no %s in job params or metadata",
			job.Params[ParamArtifactKey], MetaSourceURL)
	}
	raw := pickParam(job, meta, ParamFetchedAt)
	if raw == "" {
		return "", time.Time{}, fmt.Errorf("counties: artifact %q has no %s in job params or metadata",
			job.Params[ParamArtifactKey], MetaFetchedAt)
	}
	fetchedAt, err = time.Parse(time.RFC3339, raw)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("counties: artifact %q has unparseable %s %q: %w",
			job.Params[ParamArtifactKey], MetaFetchedAt, raw, err)
	}
	return sourceURL, fetchedAt.UTC(), nil
}

// pickParam reads a value from the job first and stored metadata second.
func pickParam(job core.Job, meta map[string]string, key string) string {
	if v := strings.TrimSpace(job.Params[key]); v != "" {
		return v
	}
	return strings.TrimSpace(meta[key])
}

// jobID derives the deterministic job identifier the architecture requires: a
// hash of source, kind and the params in sorted order, so re-enqueueing
// identical work is detectable.
func jobID(source string, kind core.JobKind, params map[string]string) string {
	keys := make([]string, 0, len(params))
	for k := range params {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	h := sha256.New()
	fmt.Fprintf(h, "%s\x1f%s", source, kind)
	for _, k := range keys {
		fmt.Fprintf(h, "\x1f%s\x1e%s", k, params[k])
	}
	return hex.EncodeToString(h.Sum(nil))[:32]
}

// newJob builds a job with a deterministic ID.
func newJob(kind core.JobKind, priority int, params map[string]string) core.Job {
	return core.Job{
		ID:       jobID(NameLegistar, kind, params),
		Source:   NameLegistar,
		Kind:     kind,
		Params:   params,
		Priority: priority,
	}
}

// nopLogger absorbs log calls when core.Deps.Log is nil so crawler code logs
// unconditionally without nil checks at each call site.
type nopLogger struct{}

// Debug, Info, Warn, Error and With discard everything.
func (nopLogger) Debug(string, ...any)      {}
func (nopLogger) Info(string, ...any)       {}
func (nopLogger) Warn(string, ...any)       {}
func (nopLogger) Error(string, ...any)      {}
func (n nopLogger) With(...any) core.Logger { return n }

// logger returns deps.Log or a no-op logger.
func logger(deps core.Deps) core.Logger {
	if deps.Log == nil {
		return nopLogger{}
	}
	return deps.Log
}
