package conferences

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"regexp"
	"strings"
	"time"

	"github.com/matt/energy-crawler/internal/core"
)

// Source is the registry source prefix and the [core.Envelope] Source value for
// every dataset in this package. All three crawlers write under it, so a
// consumer joins Gastech and Clarion rows without knowing which produced them.
const Source = "conferences"

// Dataset names. There are exactly three and every crawler here emits into the
// same ones.
const (
	// DatasetEvent holds one row per conference edition.
	DatasetEvent = "event"
	// DatasetSession holds one row per session, talk or panel.
	DatasetSession = "session"
	// DatasetSpeaker holds one row per person per event, including the
	// sessions they appear in.
	DatasetSpeaker = "speaker"
)

// Raw-artifact prefixes. These name the shape of the captured bytes under
// raw/conferences/, which is not the same question as which record dataset
// they end up feeding: one Clarion page yields speaker rows or session rows
// depending on what schema.org type it turns out to declare, so filing its
// bytes under either would be a guess made before the parse.
const (
	// RawAgenda holds one Gastech agenda response.
	RawAgenda = "agenda"
	// RawSitemap holds a Clarion sitemap index or urlset.
	RawSitemap = "sitemap"
	// RawPage holds a Clarion speaker or session HTML page.
	RawPage = "page"
)

// Metadata keys written alongside a raw artifact. A parse job reconstructs
// provenance from these rather than re-deriving it, so a parser fix is
// replayable against bytes already captured.
const (
	// MetaSourceURL records the URL the artifact was fetched from.
	MetaSourceURL = "source_url"
	// MetaFetchedAt records the fetch time as RFC 3339.
	MetaFetchedAt = "fetched_at"
	// MetaDataset records which dataset family the artifact belongs to.
	MetaDataset = "dataset"
	// MetaEvent records the event slug (Gastech) or site slug (Clarion) the
	// artifact was fetched for.
	MetaEvent = "event"
	// MetaDoc records which document kind a Clarion artifact is: a sitemap
	// index, a sitemap urlset, or a content page. See [DocKind].
	MetaDoc = "doc"
	// MetaLastMod records the <lastmod> a Clarion sitemap published for a URL.
	// It is the source's own notion of when the page changed and becomes the
	// record's ObservedAt.
	MetaLastMod = "lastmod"
)

// Job parameter keys. They are the only contract between a discover job and the
// fetch and parse jobs it fans out into, so they are named constants rather
// than string literals scattered across call sites.
const (
	// ParamEvent carries the event slug (Gastech) or site slug (Clarion).
	ParamEvent = "event"
	// ParamURL carries an absolute URL to fetch. Used by the Clarion crawler,
	// whose fetch targets are discovered from a sitemap rather than built from
	// a template.
	ParamURL = "url"
	// ParamDoc carries a [DocKind].
	ParamDoc = "doc"
	// ParamLastMod carries a sitemap <lastmod> as RFC 3339.
	ParamLastMod = "lastmod"
	// ParamArtifactKey names the stored artifact a parse job reads.
	ParamArtifactKey = "artifact_key"
	// ParamSourceURL and ParamFetchedAt let a replay override stored metadata.
	ParamSourceURL = "source_url"
	ParamFetchedAt = "fetched_at"
)

// DocKind classifies a Clarion artifact so a parse job knows what it is holding
// without sniffing the bytes.
type DocKind string

const (
	// DocSitemapIndex is a <sitemapindex> listing child sitemaps.
	DocSitemapIndex DocKind = "sitemap_index"
	// DocSitemapURLSet is a <urlset> listing individual page URLs.
	DocSitemapURLSet DocKind = "sitemap_urlset"
	// DocPage is a speaker or session HTML page.
	DocPage DocKind = "page"
)

// artifactKey builds a content-addressed object key in the layout
// docs/ARCHITECTURE.md fixes for every source:
//
//	raw/{source}/{dataset}/{yyyy}/{mm}/{dd}/{sha256[:12]}-{filename}
//
// Hashing the body rather than the URL is what makes a re-fetch of unchanged
// bytes a no-op instead of a duplicate.
func artifactKey(dataset string, at time.Time, body []byte, filename string) string {
	sum := sha256.Sum256(body)
	return fmt.Sprintf("raw/%s/%s/%s/%s-%s",
		Source, dataset, at.UTC().Format("2006/01/02"),
		hex.EncodeToString(sum[:])[:12], safeFilename(filename))
}

// unsafeFilenameChars matches everything not permitted in the filename segment
// of an object key. Clarion filenames are derived from URLs supplied by a
// sitemap, which is untrusted input: an unescaped "/" or ".." would move the
// artifact out of its prefix, and both object stores reject such a key outright.
var unsafeFilenameChars = regexp.MustCompile(`[^a-zA-Z0-9._-]+`)

// maxFilenameLen bounds the filename segment. A URL-derived slug can be long,
// and a filesystem path component tops out at 255 bytes.
const maxFilenameLen = 120

// safeFilename reduces an arbitrary string to a single safe key segment.
func safeFilename(s string) string {
	s = unsafeFilenameChars.ReplaceAllString(strings.TrimSpace(s), "-")
	s = strings.Trim(s, ".-")
	if s == "" {
		return "artifact"
	}
	if len(s) > maxFilenameLen {
		s = strings.Trim(s[:maxFilenameLen], ".-")
	}
	if s == "" {
		return "artifact"
	}
	return s
}

// storeArtifact writes fetched bytes verbatim with the provenance metadata a
// later parse job needs. It returns whether the object already existed, so a
// caller can report a no-op honestly instead of silently re-writing identical
// bytes.
func storeArtifact(ctx context.Context, store core.ObjectStore, key string, body []byte, meta map[string]string) (existed bool, err error) {
	if store == nil {
		return false, fmt.Errorf("conferences: nil object store")
	}
	existed, err = store.Exists(ctx, key)
	if err != nil {
		return false, fmt.Errorf("conferences: stat artifact %s: %w", key, err)
	}
	if existed {
		return true, nil
	}
	if err := store.Put(ctx, key, bytes.NewReader(body), meta); err != nil {
		return false, fmt.Errorf("conferences: store artifact %s: %w", key, err)
	}
	return false, nil
}

// loadArtifact reads a stored artifact and the provenance metadata written with
// it. The metadata map is never nil on success.
func loadArtifact(ctx context.Context, store core.ObjectStore, key string) ([]byte, map[string]string, error) {
	if store == nil {
		return nil, nil, fmt.Errorf("conferences: nil object store")
	}
	rc, err := store.Get(ctx, key)
	if err != nil {
		return nil, nil, fmt.Errorf("conferences: read artifact %s: %w", key, err)
	}
	defer func() { _ = rc.Close() }()
	body, err := io.ReadAll(rc)
	if err != nil {
		return nil, nil, fmt.Errorf("conferences: read artifact %s: %w", key, err)
	}
	meta, err := store.Meta(ctx, key)
	if err != nil {
		return nil, nil, fmt.Errorf("conferences: read artifact metadata %s: %w", key, err)
	}
	if meta == nil {
		meta = map[string]string{}
	}
	return body, meta, nil
}

// provenance recovers the SourceURL and FetchedAt a parse job must stamp on
// every record. Job params win over stored metadata so that a replay can
// override, and a missing fetch time is an error rather than a zero timestamp:
// records.Validate would reject the envelope anyway, and failing here names the
// artifact instead of the record.
func provenance(job core.Job, meta map[string]string) (sourceURL string, fetchedAt time.Time, err error) {
	sourceURL = pickParam(job, meta, ParamSourceURL)
	if sourceURL == "" {
		return "", time.Time{}, fmt.Errorf("conferences: artifact %q has no %s in job params or metadata",
			job.Params[ParamArtifactKey], MetaSourceURL)
	}
	raw := pickParam(job, meta, ParamFetchedAt)
	if raw == "" {
		return "", time.Time{}, fmt.Errorf("conferences: artifact %q has no %s in job params or metadata",
			job.Params[ParamArtifactKey], MetaFetchedAt)
	}
	fetchedAt, err = time.Parse(time.RFC3339, raw)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("conferences: artifact %q has unparseable %s %q: %w",
			job.Params[ParamArtifactKey], MetaFetchedAt, raw, err)
	}
	return sourceURL, fetchedAt.UTC(), nil
}

// pickParam reads a value from the job first and the stored metadata second.
func pickParam(job core.Job, meta map[string]string, key string) string {
	if v := strings.TrimSpace(job.Params[key]); v != "" {
		return v
	}
	return strings.TrimSpace(meta[key])
}

// nopLogger absorbs log calls when core.Deps.Log is nil, so that every crawler
// can log unconditionally without a nil check at each call site.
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

// now returns the injected clock's time. Nothing in this package reads the wall
// clock directly: a test that cannot control time cannot assert on it.
func now(deps core.Deps) time.Time {
	if deps.Clock == nil {
		return time.Time{}
	}
	return deps.Clock.Now()
}
