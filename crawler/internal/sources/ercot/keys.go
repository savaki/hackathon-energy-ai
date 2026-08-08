package ercot

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/matt/energy-crawler/internal/core"
)

// Source and dataset identifiers. Source is the publisher; Dataset selects the
// table within it and appears in both the object key and every Envelope.
const (
	// Source is the registry key and core.Envelope.Source value.
	Source = "ercot.gis"
	// EnvelopeSource is the publisher name recorded on every record. It is
	// deliberately shorter than the registry key so that records/ercot/... is
	// one directory per publisher rather than one per dataset feed.
	EnvelopeSource = "ercot"

	// DatasetLargeGen holds one record per large-generator project per edition.
	DatasetLargeGen = "gis_large_gen"
	// DatasetSmallGen holds one record per small-generator project per edition.
	DatasetSmallGen = "gis_small_gen"
	// DatasetInactive holds the Inactive Projects sheet.
	DatasetInactive = "gis_inactive"
	// DatasetCancellation holds the Cancellation Update sheet.
	DatasetCancellation = "gis_cancellation"
	// DatasetCommissioning holds the Commissioning Update sheet.
	DatasetCommissioning = "gis_commissioning"
	// DatasetChange holds month-over-month field changes. This is the
	// differentiating dataset: see [Diff].
	DatasetChange = "gis_change"

	// RecordTypeChange is the payload's self-describing type tag, as named in
	// docs/SOURCES.md.
	RecordTypeChange = "ercot.gis.change"

	// SchemaVersion is the payload schema version stamped on every envelope.
	SchemaVersion = 1
)

// Endpoints. Both are disallowed by ERCOT's robots.txt for every user agent;
// see [Config.AllowRobotsDisallowed].
const (
	// ListURL is the archive listing. Anonymous, no key.
	ListURL = "https://www.ercot.com/misapp/servlets/IceDocListJsonWS?reportTypeId=15933"
	// ReportTypeID is the archive report type this crawler consumes.
	ReportTypeID = "15933"

	downloadBase = "https://www.ercot.com/misdownload/servlets/mirDownload?mimic_duns=000000000&doclookupId="
)

// rawPrefix is the object-key prefix for captured artifacts. The layout is
// docs/ARCHITECTURE.md's raw/{source}/{dataset}/{yyyy}/{mm}/{dd}/{sha}-{name}.
const rawPrefix = "raw/ercot/gis/"

// unsafeKeyChars matches anything the local object store rejects in a key.
// ConstructedName comes from a third-party response and lands in a filesystem
// path, so it is sanitised before use rather than trusted.
var unsafeKeyChars = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

// ArtifactKey returns the object-store key an edition's bytes are stored under.
//
// The date path segments come from the edition's PublishDate in ERCOT's own
// offset, not from the fetch time, so the key is identical on every replay and
// a re-fetch overwrites rather than duplicating. sum is the SHA-256 of the
// bytes; its first 12 hex characters make the key content-addressed, so a
// changed artifact for the same edition lands beside the original instead of
// silently replacing it.
func ArtifactKey(e Edition, sum []byte) string {
	return artifactDir(e) + shortSum(sum) + "-" + artifactFilename(e)
}

// artifactDir is the object-key directory for an edition: everything up to and
// including the trailing slash.
func artifactDir(e Edition) string {
	return rawPrefix + e.PublishDate.Format("2006/01/02") + "/"
}

// artifactFilename is the sanitised ConstructedName used as the key's filename
// component. It is derived only from the edition, never from the bytes, so a
// stored artifact can be located by name before its hash is known.
func artifactFilename(e Edition) string {
	name := e.ConstructedName
	if name == "" {
		name = fmt.Sprintf("GIS_Report_%s.xlsx", e.Period)
	}
	name = unsafeKeyChars.ReplaceAllString(name, "_")
	name = strings.Trim(name, "._-")
	if name == "" {
		name = "edition.xlsx"
	}
	// Bound the filename so a hostile ConstructedName cannot exceed path limits.
	if len(name) > 160 {
		name = name[:160]
	}
	return name
}

// shortSum renders the key's content-address component.
func shortSum(sum []byte) string {
	h := hex.EncodeToString(sum)
	if len(h) > 12 {
		h = h[:12]
	}
	if h == "" {
		h = "000000000000"
	}
	return h
}

// contentSum returns the SHA-256 of b.
func contentSum(b []byte) []byte {
	s := sha256.Sum256(b)
	return s[:]
}

// Job parameter names. They are exported so the CLI can construct a job by
// hand — replaying one edition's parse is a routine debugging operation.
const (
	// ParamMode selects snapshot or diff behaviour on a parse job.
	ParamMode = "mode"
	// ParamForce re-fetches and re-parses even when the artifact is already
	// stored.
	ParamForce = "force"
	// ParamLimit caps discovery fan-out to the newest N editions. Absent or 0
	// means every edition, which is the point of this source.
	ParamLimit = "limit"
	// ParamSincePeriod restricts discovery to editions at or after a YYYY-MM.
	ParamSincePeriod = "since_period"
	// ParamNoDiff suppresses emission of diff jobs from a snapshot parse.
	ParamNoDiff = "no_diff"
	// ParamIngest selects the acquisition mode: "drop" (default) or "network".
	ParamIngest = "ingest"
	// ParamDropPath is the local file a drop-mode fetch job ingests.
	ParamDropPath = "drop_path"

	// ParamDocID identifies the edition to fetch.
	ParamDocID = "doc_id"
	// ParamConstructedName is the archive filename, preserved into the key.
	ParamConstructedName = "constructed_name"
	// ParamFriendlyName is the human report name.
	ParamFriendlyName = "friendly_name"
	// ParamPublishDate is the edition's PublishDate in RFC3339, offset intact.
	ParamPublishDate = "publish_date"
	// ParamPeriod is the edition's calendar month as YYYY-MM.
	ParamPeriod = "period"
	// ParamArtifactKey names the stored artifact a parse job reads.
	ParamArtifactKey = "artifact_key"

	// Diff-mode parameters describing the older ("from") and newer ("to") side.
	ParamFromKey         = "from_key"
	ParamFromPeriod      = "from_period"
	ParamFromPublishDate = "from_publish_date"
	ParamToKey           = "to_key"
	ParamToPeriod        = "to_period"
	ParamToPublishDate   = "to_publish_date"
)

// Parse modes for [ParamMode].
const (
	// ModeSnapshot parses one edition into project records. The default.
	ModeSnapshot = "snapshot"
	// ModeDiff compares two adjacent editions and emits change records.
	ModeDiff = "diff"
)

// newJob builds a job with a deterministic ID.
//
// core.Job.ID is documented as a hash of Source+Kind+Params so that
// re-enqueueing identical work is detectable. Deriving it here rather than
// relying on the queue keeps the ID stable no matter which Queue
// implementation the job travels through.
func newJob(kind core.JobKind, priority int, params map[string]string) core.Job {
	return core.Job{
		ID:       jobID(Source, kind, params),
		Source:   Source,
		Kind:     kind,
		Params:   params,
		Priority: priority,
	}
}

// jobID hashes source, kind and the sorted parameter set.
func jobID(source string, kind core.JobKind, params map[string]string) string {
	h := sha256.New()
	// A unit separator between components stops ("ab","c") colliding with
	// ("a","bc") the way naive concatenation would.
	const sep = "\x1f"
	h.Write([]byte(source))
	h.Write([]byte(sep))
	h.Write([]byte(kind))
	for _, k := range slices.Sorted(maps.Keys(params)) {
		h.Write([]byte(sep))
		h.Write([]byte(k))
		h.Write([]byte("="))
		h.Write([]byte(params[k]))
	}
	return hex.EncodeToString(h.Sum(nil))
}

// fetchJob builds the fetch job for one edition.
func fetchJob(e Edition, force bool) core.Job {
	p := map[string]string{
		ParamDocID:           e.DocID,
		ParamConstructedName: e.ConstructedName,
		ParamFriendlyName:    e.FriendlyName,
		ParamPublishDate:     e.PublishDate.Format(timeLayout),
		ParamPeriod:          e.Period.String(),
	}
	if force {
		p[ParamForce] = "true"
	}
	// Newer editions first: a cold start should produce current data early,
	// then backfill history behind it.
	return newJob(core.KindFetch, e.Period.Year*12+int(e.Period.Month), p)
}

// snapshotParseJob builds the parse job for a stored edition.
func snapshotParseJob(e Edition, artifactKey string, noDiff bool) core.Job {
	p := map[string]string{
		ParamMode:            ModeSnapshot,
		ParamArtifactKey:     artifactKey,
		ParamDocID:           e.DocID,
		ParamFriendlyName:    e.FriendlyName,
		ParamPublishDate:     e.PublishDate.Format(timeLayout),
		ParamPeriod:          e.Period.String(),
		ParamConstructedName: e.ConstructedName,
	}
	if noDiff {
		p[ParamNoDiff] = "true"
	}
	return newJob(core.KindParse, 0, p)
}

// diffJob builds the parse job that compares two adjacent editions.
func diffJob(from, to editionRef) core.Job {
	return newJob(core.KindParse, 0, map[string]string{
		ParamMode:            ModeDiff,
		ParamFromKey:         from.Key,
		ParamFromPeriod:      from.Period.String(),
		ParamFromPublishDate: from.PublishDate.Format(timeLayout),
		ParamToKey:           to.Key,
		ParamToPeriod:        to.Period.String(),
		ParamToPublishDate:   to.PublishDate.Format(timeLayout),
	})
}

// timeLayout is how timestamps travel in job params and object metadata.
// RFC3339 keeps ERCOT's -05:00 offset, which the date path segments depend on.
const timeLayout = "2006-01-02T15:04:05Z07:00"
