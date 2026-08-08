package oempress

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/matt/energy-crawler/internal/core"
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
// of an object key. Filenames here derive from URLs supplied by a feed or a
// sitemap, which is untrusted input: an unescaped "/" or ".." would move the
// artifact out of its prefix.
var unsafeFilenameChars = regexp.MustCompile(`[^a-zA-Z0-9._-]+`)

// maxFilenameLen bounds the filename segment; a filesystem path component tops
// out at 255 bytes and press-release slugs run long.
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
		return false, fmt.Errorf("oempress: nil object store")
	}
	existed, err = store.Exists(ctx, key)
	if err != nil {
		return false, fmt.Errorf("oempress: stat artifact %s: %w", key, err)
	}
	if existed {
		return true, nil
	}
	if err := store.Put(ctx, key, bytes.NewReader(body), meta); err != nil {
		return false, fmt.Errorf("oempress: store artifact %s: %w", key, err)
	}
	return false, nil
}

// loadArtifact reads a stored artifact and the provenance metadata written
// with it. The metadata map is never nil on success.
func loadArtifact(ctx context.Context, store core.ObjectStore, key string) ([]byte, map[string]string, error) {
	if store == nil {
		return nil, nil, fmt.Errorf("oempress: nil object store")
	}
	rc, err := store.Get(ctx, key)
	if err != nil {
		return nil, nil, fmt.Errorf("oempress: read artifact %s: %w", key, err)
	}
	defer func() { _ = rc.Close() }()
	body, err := io.ReadAll(rc)
	if err != nil {
		return nil, nil, fmt.Errorf("oempress: read artifact %s: %w", key, err)
	}
	meta, err := store.Meta(ctx, key)
	if err != nil {
		return nil, nil, fmt.Errorf("oempress: read artifact metadata %s: %w", key, err)
	}
	if meta == nil {
		meta = map[string]string{}
	}
	return body, meta, nil
}

// provenance recovers the SourceURL and FetchedAt a parse job must stamp on
// every record. Job params win over stored metadata so that a replay can
// override, and a missing fetch time is an error rather than a zero timestamp.
func provenance(job core.Job, meta map[string]string) (sourceURL string, fetchedAt time.Time, err error) {
	sourceURL = pickParam(job, meta, ParamSourceURL)
	if sourceURL == "" {
		return "", time.Time{}, fmt.Errorf("oempress: artifact %q has no %s in job params or metadata",
			job.Params[ParamArtifactKey], MetaSourceURL)
	}
	raw := pickParam(job, meta, ParamFetchedAt)
	if raw == "" {
		return "", time.Time{}, fmt.Errorf("oempress: artifact %q has no %s in job params or metadata",
			job.Params[ParamArtifactKey], MetaFetchedAt)
	}
	fetchedAt, err = time.Parse(time.RFC3339, raw)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("oempress: artifact %q has unparseable %s %q: %w",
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

// CanonicalURL normalises an article URL into the natural-key form: scheme and
// host lower-cased, default port dropped, fragment and query stripped, and a
// trailing slash trimmed from a non-root path.
//
// The query is stripped deliberately. Neither publisher's article URLs carry a
// meaningful query, and a tracking parameter (?utm_source=...) appearing on a
// feed one week and not the next would otherwise split one press release into
// two records.
func CanonicalURL(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return "", fmt.Errorf("oempress: bad URL %q: %w", raw, err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return "", fmt.Errorf("oempress: refusing non-HTTP URL %q", raw)
	}
	u.Scheme = strings.ToLower(u.Scheme)
	host := strings.ToLower(u.Hostname())
	if p := u.Port(); p != "" && p != defaultPort(u.Scheme) {
		host += ":" + p
	}
	u.Host = host
	u.Fragment = ""
	u.RawQuery = ""
	if u.Path != "/" {
		u.Path = strings.TrimSuffix(u.Path, "/")
	}
	return u.String(), nil
}

// defaultPort returns the scheme's default port.
func defaultPort(scheme string) string {
	if scheme == "http" {
		return "80"
	}
	return "443"
}

// checkSameSite refuses to fetch a URL from a different host than the
// publisher's own index document.
//
// Feed and sitemap contents are publisher-controlled but are still input: a
// compromised or misconfigured feed listing an off-site URL would otherwise
// turn this crawler into an open redirect against whatever host it names,
// using our user-agent and our politeness budget.
func checkSameSite(indexURL, target string) error {
	base, err := url.Parse(indexURL)
	if err != nil {
		return fmt.Errorf("oempress: bad index URL %q: %w", indexURL, err)
	}
	u, err := url.Parse(target)
	if err != nil {
		return fmt.Errorf("oempress: bad target URL %q: %w", target, err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("oempress: refusing non-HTTP target %q", target)
	}
	if !strings.EqualFold(u.Hostname(), base.Hostname()) || portOf(u) != portOf(base) {
		return fmt.Errorf("oempress: refusing off-site target %q (index is %s)", target, base.Host)
	}
	return nil
}

// portOf returns a URL's port with the scheme default filled in, so
// "https://x" and "https://x:443" compare equal and "https://x:8443" does not.
func portOf(u *url.URL) string {
	if p := u.Port(); p != "" {
		return p
	}
	return defaultPort(strings.ToLower(u.Scheme))
}

// nopLogger absorbs log calls when core.Deps.Log is nil, so every call site
// can log unconditionally.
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
// wall clock directly: a test that cannot control time cannot assert on it.
func now(deps core.Deps) time.Time {
	if deps.Clock == nil {
		return time.Time{}
	}
	return deps.Clock.Now()
}
