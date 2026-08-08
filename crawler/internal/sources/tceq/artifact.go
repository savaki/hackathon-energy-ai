package tceq

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/matt/energy-crawler/internal/core"
)

// Source is the registry source prefix and the [core.Envelope] Source value for
// every dataset in this package.
const Source = "tceq"

// Metadata keys written alongside a raw artifact. A parse job reconstructs
// provenance from these rather than re-deriving it, so a parser fix is
// replayable against bytes already captured.
const (
	// MetaSourceURL records the URL the artifact was fetched from.
	MetaSourceURL = "source_url"
	// MetaFetchedAt records the fetch time as RFC 3339.
	MetaFetchedAt = "fetched_at"
	// MetaDataset records which dataset the artifact belongs to.
	MetaDataset = "dataset"
	// MetaUnitID records the NSR unit_id filter the artifact was fetched with.
	// Absent for permit-search artifacts.
	MetaUnitID = "unit_id"
	// MetaPage records the zero-based permit-search page number.
	MetaPage = "page"
)

// Job parameter keys. They are the only contract between a discover job and the
// fetch job it fans out into, so they are named constants rather than string
// literals scattered across call sites.
const (
	ParamUnitID      = "unit_id"
	ParamFrom        = "from"
	ParamTo          = "to"
	ParamPage        = "page"
	ParamPageSize    = "page_size"
	ParamArtifactKey = "artifact_key"
	ParamSourceURL   = "source_url"
	ParamFetchedAt   = "fetched_at"
	ParamForce       = "force"
)

// dateParam is the layout used for from/to job parameters and for the TCEQ
// ColdFusion date fields alike.
const dateParam = "01/02/2006"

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
		hex.EncodeToString(sum[:])[:12], filename)
}

// storeArtifact writes fetched bytes verbatim with the provenance metadata a
// later parse job needs. It returns the key and whether the object already
// existed, so a caller can report a no-op honestly instead of silently
// re-writing identical bytes.
func storeArtifact(ctx context.Context, store core.ObjectStore, key string, body []byte, meta map[string]string) (existed bool, err error) {
	if store == nil {
		return false, fmt.Errorf("tceq: nil object store")
	}
	existed, err = store.Exists(ctx, key)
	if err != nil {
		return false, fmt.Errorf("tceq: stat artifact %s: %w", key, err)
	}
	if existed {
		return true, nil
	}
	if err := store.Put(ctx, key, bytes.NewReader(body), meta); err != nil {
		return false, fmt.Errorf("tceq: store artifact %s: %w", key, err)
	}
	return false, nil
}

// loadArtifact reads a stored artifact and the provenance metadata written with
// it. The metadata map is never nil on success.
func loadArtifact(ctx context.Context, store core.ObjectStore, key string) ([]byte, map[string]string, error) {
	if store == nil {
		return nil, nil, fmt.Errorf("tceq: nil object store")
	}
	rc, err := store.Get(ctx, key)
	if err != nil {
		return nil, nil, fmt.Errorf("tceq: read artifact %s: %w", key, err)
	}
	defer func() { _ = rc.Close() }()
	body, err := io.ReadAll(rc)
	if err != nil {
		return nil, nil, fmt.Errorf("tceq: read artifact %s: %w", key, err)
	}
	meta, err := store.Meta(ctx, key)
	if err != nil {
		return nil, nil, fmt.Errorf("tceq: read artifact metadata %s: %w", key, err)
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
	pick := func(k string) string {
		if v := strings.TrimSpace(job.Params[k]); v != "" {
			return v
		}
		return strings.TrimSpace(meta[k])
	}
	sourceURL = pick(ParamSourceURL)
	if sourceURL == "" {
		return "", time.Time{}, fmt.Errorf("tceq: artifact %q has no %s in job params or metadata",
			job.Params[ParamArtifactKey], MetaSourceURL)
	}
	raw := pick(ParamFetchedAt)
	if raw == "" {
		return "", time.Time{}, fmt.Errorf("tceq: artifact %q has no %s in job params or metadata",
			job.Params[ParamArtifactKey], MetaFetchedAt)
	}
	fetchedAt, err = time.Parse(time.RFC3339, raw)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("tceq: artifact %q has unparseable %s %q: %w",
			job.Params[ParamArtifactKey], MetaFetchedAt, raw, err)
	}
	return sourceURL, fetchedAt.UTC(), nil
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
