package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/matt/energy-crawler/internal/parse/records"
)

// recordPartSuffix is the object-key suffix of an emitted record batch. It is
// the one thing `inspect` decodes rather than dumping, because a gzipped JSONL
// part is the object an operator most often wants to read.
const recordPartSuffix = ".jsonl.gz"

// lsReport is the --json shape of `crawlctl ls`.
type lsReport struct {
	Prefix    string   `json:"prefix"`
	Keys      []string `json:"keys"`
	Total     int      `json:"total"`
	Truncated bool     `json:"truncated"`
}

// runLs implements `crawlctl ls`.
func runLs(ctx context.Context, a *app, args []string) error {
	fs := a.newFlagSet("ls")
	var (
		prefix = fs.String("prefix", "", "object-key prefix to list (empty lists everything)")
		limit  = fs.Int("limit", 0, "stop after this many keys (0 means no limit)")
	)
	fs.Usage = func() {
		fmt.Fprint(a.stderr, "Usage: crawlctl ls [flags]\n\n"+
			"List object-store keys under a prefix. The prefix is a string prefix, not a\n"+
			"path prefix, matching S3 semantics on both backends.\n\nFlags:\n")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return usageErrorf("ls takes no positional arguments, got %q (did you mean --prefix=%s?)",
			fs.Args(), fs.Arg(0))
	}
	if *limit < 0 {
		return usageErrorf("--limit must not be negative, got %d", *limit)
	}

	b, err := a.openBackend(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = b.Close() }()

	keys, err := b.Store.List(ctx, *prefix)
	if err != nil {
		return fmt.Errorf("list %q: %w", *prefix, err)
	}

	if keys == nil {
		// An empty result must marshal as [] rather than null: a consumer
		// distinguishing "no keys" from "field absent" should not have to.
		keys = []string{}
	}
	report := lsReport{Prefix: *prefix, Keys: keys, Total: len(keys)}
	if *limit > 0 && len(keys) > *limit {
		report.Keys = keys[:*limit]
		report.Truncated = true
	}

	if a.global.JSON {
		return a.emitJSON(report)
	}
	for _, k := range report.Keys {
		fmt.Fprintln(a.stdout, k)
	}
	if report.Truncated {
		fmt.Fprintf(a.stderr, "crawlctl: showing %d of %d keys; raise --limit to see the rest\n",
			len(report.Keys), report.Total)
	}
	if report.Total == 0 {
		fmt.Fprintf(a.stderr, "crawlctl: no objects under prefix %q\n", *prefix)
	}
	return nil
}

// inspectReport is the --json shape of `crawlctl inspect`.
type inspectReport struct {
	Key    string            `json:"key"`
	Bytes  int               `json:"bytes"`
	SHA256 string            `json:"sha256"`
	Meta   map[string]string `json:"meta,omitempty"`
	// Records is populated for a decoded record part.
	Records      []json.RawMessage `json:"records,omitempty"`
	RecordCount  int               `json:"record_count,omitempty"`
	RecordsShown int               `json:"records_shown,omitempty"`
	// Text is populated for a textual object that was not a record part.
	Text string `json:"text,omitempty"`
	// Binary reports that the body was neither, and was not dumped.
	Binary bool `json:"binary,omitempty"`
}

// runInspect implements `crawlctl inspect`.
func runInspect(ctx context.Context, a *app, args []string) error {
	fs := a.newFlagSet("inspect")
	var (
		key   = fs.String("key", "", "object key to read (required)")
		limit = fs.Int("limit", 5, "how many records or lines of a text body to show (0 means all)")
		raw   = fs.Bool("raw", false, "write the object's bytes to stdout and nothing else")
	)
	fs.Usage = func() {
		fmt.Fprint(a.stderr, "Usage: crawlctl inspect --key=KEY [flags]\n\n"+
			"Read one object. A "+recordPartSuffix+" part is decoded into envelopes; a textual\n"+
			"object is shown as text; anything else reports its size and hash rather than\n"+
			"spraying bytes at a terminal. Use --raw to get the bytes.\n\nFlags:\n")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return usageErrorf("inspect takes no positional arguments, got %q (did you mean --key=%s?)",
			fs.Args(), fs.Arg(0))
	}
	if strings.TrimSpace(*key) == "" {
		return usageErrorf("inspect needs --key")
	}
	if *limit < 0 {
		return usageErrorf("--limit must not be negative, got %d", *limit)
	}

	b, err := a.openBackend(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = b.Close() }()

	rc, err := b.Store.Get(ctx, *key)
	if err != nil {
		return fmt.Errorf("read %q: %w", *key, err)
	}
	defer func() { _ = rc.Close() }()

	if *raw {
		// Streamed rather than buffered: a raw dump is exactly the case where
		// the object may be a multi-hundred-megabyte bulk artifact.
		if _, err := io.Copy(a.stdout, rc); err != nil {
			return fmt.Errorf("read %q: %w", *key, err)
		}
		return rc.Close()
	}

	body, err := io.ReadAll(rc)
	if err != nil {
		return fmt.Errorf("read %q: %w", *key, err)
	}
	if err := rc.Close(); err != nil {
		return fmt.Errorf("close %q: %w", *key, err)
	}

	sum := sha256.Sum256(body)
	report := inspectReport{Key: *key, Bytes: len(body), SHA256: hex.EncodeToString(sum[:])}

	// Metadata is best-effort: an artifact migrated with `aws s3 sync` carries
	// its metadata in a sidecar the S3 adapter does not read, so a missing map
	// is a known state rather than a fault.
	if meta, err := b.Store.Meta(ctx, *key); err == nil {
		report.Meta = meta
	} else {
		fmt.Fprintf(a.stderr, "crawlctl: metadata for %q is unavailable: %v\n", *key, err)
	}

	switch {
	case strings.HasSuffix(*key, recordPartSuffix):
		envs, err := records.ReadBatch(bytes.NewReader(body))
		if err != nil {
			return fmt.Errorf("decode record part %q: %w", *key, err)
		}
		report.RecordCount = len(envs)
		shown := envs
		if *limit > 0 && len(shown) > *limit {
			shown = shown[:*limit]
		}
		report.RecordsShown = len(shown)
		for _, e := range shown {
			enc, err := json.Marshal(e)
			if err != nil {
				return fmt.Errorf("re-encode envelope: %w", err)
			}
			report.Records = append(report.Records, enc)
		}
	case isText(body):
		report.Text = headLines(string(body), *limit)
	default:
		report.Binary = true
	}

	if a.global.JSON {
		return a.emitJSON(report)
	}
	return writeInspect(a.stdout, report, *limit)
}

// writeInspect renders the human-readable object view.
func writeInspect(w io.Writer, r inspectReport, limit int) error {
	fmt.Fprintf(w, "key:    %s\nbytes:  %d\nsha256: %s\n", r.Key, r.Bytes, r.SHA256)
	if len(r.Meta) > 0 {
		fmt.Fprintln(w, "metadata:")
		keys := make([]string, 0, len(r.Meta))
		for k := range r.Meta {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			fmt.Fprintf(w, "  %s = %s\n", k, r.Meta[k])
		}
	}
	switch {
	case r.RecordCount > 0 || len(r.Records) > 0:
		fmt.Fprintf(w, "records: %d (showing %d)\n", r.RecordCount, r.RecordsShown)
		for _, raw := range r.Records {
			var buf bytes.Buffer
			if err := json.Indent(&buf, raw, "  ", "  "); err != nil {
				return err
			}
			fmt.Fprintf(w, "  %s\n", buf.String())
		}
		if limit > 0 && r.RecordCount > r.RecordsShown {
			fmt.Fprintf(w, "  … %d more; raise --limit or use --limit=0\n", r.RecordCount-r.RecordsShown)
		}
	case r.Binary:
		fmt.Fprintln(w, "body:   binary; use --raw to write the bytes to stdout")
	default:
		fmt.Fprintln(w, "body:")
		fmt.Fprintln(w, r.Text)
	}
	return nil
}

// isText reports whether body can be shown in a terminal without damage. A NUL
// byte or invalid UTF-8 is treated as binary, which covers every xlsx and gzip
// artifact this system stores.
func isText(body []byte) bool {
	if len(body) == 0 {
		return true
	}
	head := body
	if len(head) > 8<<10 {
		head = head[:8<<10]
	}
	if bytes.IndexByte(head, 0) >= 0 {
		return false
	}
	return utf8.Valid(head)
}

// headLines returns at most n lines of s. n <= 0 means all of it.
func headLines(s string, n int) string {
	if n <= 0 {
		return s
	}
	lines := strings.SplitN(s, "\n", n+1)
	if len(lines) > n {
		return strings.Join(lines[:n], "\n") + "\n…"
	}
	return s
}
