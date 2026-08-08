package rrc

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

// Source is the [core.Envelope] Source value for every dataset in this
// package. Registry names are per-crawler: [PermitsName] and [PipelinesName].
const Source = "rrc"

// Registry names. One crawler per dataset, following the puct/tceq pattern.
const (
	// PermitsName is the registry key of [PermitsCrawler].
	PermitsName = "rrc.permits"
	// PipelinesName is the registry key of [PipelinesCrawler].
	PipelinesName = "rrc.pipelines"
)

// Dataset names used in record envelopes and object-store keys.
const (
	// DatasetDrillingPermits holds W-1 drilling-permit records parsed from the
	// daily master file.
	DatasetDrillingPermits = "drilling_permits"
	// DatasetPipelines holds pipeline-segment records from the TPMS layer.
	DatasetPipelines = "pipelines"
)

// SchemaVersion is stamped on every envelope this package emits.
const SchemaVersion = 1

// Metadata keys written alongside a raw artifact so a parse job can
// reconstruct provenance without re-deriving it.
const (
	MetaSourceURL = "source_url"
	MetaFetchedAt = "fetched_at"
	MetaDataset   = "dataset"
	MetaFilename  = "filename"
)

// Job parameter keys — the only contract between a discover job and the fetch
// and parse jobs it fans out into.
const (
	// ParamLinkURL is the GoAnywhere public-link URL a fetch resolves.
	ParamLinkURL = "link_url"
	// ParamFilename is the file within the GoAnywhere listing to download.
	ParamFilename = "filename"
	// ParamModified is the listing's ModifiedOn value for the file, RFC 3339.
	// It makes the fetch job's ID change exactly when the file does.
	ParamModified = "modified"
	// ParamArtifactKey names the stored raw bytes a parse job reads.
	ParamArtifactKey = "artifact_key"
	// ParamSourceURL carries provenance from fetch to parse.
	ParamSourceURL = "source_url"
	// ParamFetchedAt carries the fetch time, RFC 3339.
	ParamFetchedAt = "fetched_at"
	// ParamOffset is the ArcGIS resultOffset a pipelines fetch starts at.
	ParamOffset = "offset"
	// ParamWhere is the ArcGIS where clause a pipelines fetch uses.
	ParamWhere = "where"
	// ParamForce disables not-modified short circuits when "true".
	ParamForce = "force"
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
		hex.EncodeToString(sum[:])[:12], filename)
}

// storeArtifact writes fetched bytes verbatim with the provenance metadata a
// later parse job needs. It returns whether the object already existed so a
// caller can report a no-op honestly.
func storeArtifact(ctx context.Context, store core.ObjectStore, key string, body []byte, meta map[string]string) (existed bool, err error) {
	if store == nil {
		return false, fmt.Errorf("rrc: nil object store")
	}
	existed, err = store.Exists(ctx, key)
	if err != nil {
		return false, fmt.Errorf("rrc: stat artifact %s: %w", key, err)
	}
	if existed {
		return true, nil
	}
	if err := store.Put(ctx, key, bytes.NewReader(body), meta); err != nil {
		return false, fmt.Errorf("rrc: store artifact %s: %w", key, err)
	}
	return false, nil
}

// loadArtifact reads a stored artifact and the provenance metadata written
// with it. The metadata map is never nil on success.
func loadArtifact(ctx context.Context, store core.ObjectStore, key string) ([]byte, map[string]string, error) {
	if store == nil {
		return nil, nil, fmt.Errorf("rrc: nil object store")
	}
	rc, err := store.Get(ctx, key)
	if err != nil {
		return nil, nil, fmt.Errorf("rrc: read artifact %s: %w", key, err)
	}
	defer func() { _ = rc.Close() }()
	body, err := io.ReadAll(rc)
	if err != nil {
		return nil, nil, fmt.Errorf("rrc: read artifact %s: %w", key, err)
	}
	meta, err := store.Meta(ctx, key)
	if err != nil {
		return nil, nil, fmt.Errorf("rrc: read artifact metadata %s: %w", key, err)
	}
	if meta == nil {
		meta = map[string]string{}
	}
	return body, meta, nil
}

// provenance recovers the SourceURL and FetchedAt a parse job must stamp on
// every record. Job params win over stored metadata so a replay can override,
// and a missing fetch time is an error rather than a zero timestamp.
func provenance(job core.Job, meta map[string]string) (sourceURL string, fetchedAt time.Time, err error) {
	pick := func(k string) string {
		if v := strings.TrimSpace(job.Params[k]); v != "" {
			return v
		}
		return strings.TrimSpace(meta[k])
	}
	sourceURL = pick(ParamSourceURL)
	if sourceURL == "" {
		return "", time.Time{}, fmt.Errorf("rrc: artifact %q has no %s in job params or metadata",
			job.Params[ParamArtifactKey], MetaSourceURL)
	}
	raw := pick(ParamFetchedAt)
	if raw == "" {
		return "", time.Time{}, fmt.Errorf("rrc: artifact %q has no %s in job params or metadata",
			job.Params[ParamArtifactKey], MetaFetchedAt)
	}
	fetchedAt, err = time.Parse(time.RFC3339, raw)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("rrc: artifact %q has unparseable %s %q: %w",
			job.Params[ParamArtifactKey], MetaFetchedAt, raw, err)
	}
	return sourceURL, fetchedAt.UTC(), nil
}

// nopLogger absorbs log calls when core.Deps.Log is nil, so every crawler can
// log unconditionally without a nil check at each call site.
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

// now returns the injected clock's time. Nothing in this package reads the
// wall clock directly.
func now(deps core.Deps) time.Time {
	if deps.Clock == nil {
		return time.Time{}
	}
	return deps.Clock.Now()
}
