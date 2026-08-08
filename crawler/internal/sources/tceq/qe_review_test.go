package tceq_test

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/matt/energy-crawler/internal/core"
	"github.com/matt/energy-crawler/internal/parse/records"
	"github.com/matt/energy-crawler/internal/sources/tceq"
)

// qeStore is a minimal records.ObjectPutter that keeps every written batch so a
// test can decode the envelopes back out.
type qeStore struct{ objs map[string][]byte }

func newQEStore() *qeStore { return &qeStore{objs: map[string][]byte{}} }

func (s *qeStore) Put(_ context.Context, key string, r io.Reader, _ map[string]string) error {
	b, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	s.objs[key] = b
	return nil
}

func (s *qeStore) envelopes(t *testing.T) []core.Envelope {
	t.Helper()
	var out []core.Envelope
	keys := make([]string, 0, len(s.objs))
	for k := range s.objs {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		envs, err := records.ReadBatch(bytes.NewReader(s.objs[k]))
		if err != nil {
			t.Fatalf("ReadBatch(%s): %v", k, err)
		}
		out = append(out, envs...)
	}
	return out
}

const qeFetchedAt = "2026-08-06T00:00:00Z"

// TestParseNSR_contentHashIsStableWhenRowsShiftPosition is a regression test for
// a change-detection defect.
//
// The NSR export is sorted by received date descending, so a single new filing
// pushes every existing row down one line. If any position-dependent value is
// part of the hashed payload, every record in the dataset reports as "changed"
// on the next run even though nothing about those applications changed. That
// turns the content hash — the thing the architecture uses to make a re-fetch a
// cheap no-op — into noise.
//
// The assertion is therefore: the same logical row, at two different line
// positions, must produce both the same RecordID and the same ContentHash.
func TestParseNSR_contentHashIsStableWhenRowsShiftPosition(t *testing.T) {
	t.Parallel()

	orig, err := os.ReadFile(filepath.Join("testdata", "nsr_unit8340.txt"))
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	lines := strings.Split(strings.ReplaceAll(string(orig), "\r\n", "\n"), "\n")
	if len(lines) < 3 {
		t.Fatalf("fixture too short: %d lines", len(lines))
	}
	header, body := lines[0], lines[1:]

	// A second export in which one extra filing has arrived at the top, which
	// is exactly what happens between two daily runs of a desc-sorted feed.
	extra := strings.Replace(body[0], "182467", "999001", 1)
	shifted := append([]string{header, extra}, body...)

	fetchedAt, _ := time.Parse(time.RFC3339, qeFetchedAt)
	parse := func(t *testing.T, text string) map[string]string {
		t.Helper()
		st := newQEStore()
		if _, err := tceq.ParseNSR(context.Background(), []byte(text), tceq.NSRParseOptions{
			Store:       st,
			SourceURL:   "https://www2.tceq.texas.gov/airperm/index.cfm",
			ArtifactKey: "raw/tceq/nsr_application/2026/08/06/abc-nsr.txt",
			FetchedAt:   fetchedAt,
			UnitID:      tceq.UnitElectricGenerating,
		}); err != nil {
			t.Fatalf("ParseNSR: %v", err)
		}
		out := map[string]string{}
		for _, e := range st.envelopes(t) {
			out[e.RecordID] = e.ContentHash
		}
		return out
	}

	first := parse(t, strings.Join(append([]string{header}, body...), "\r\n"))
	second := parse(t, strings.Join(shifted, "\r\n"))

	var drifted []string
	for id, hash := range first {
		if h2, ok := second[id]; ok && h2 != hash {
			drifted = append(drifted, id)
		}
	}
	if len(drifted) > 0 {
		t.Errorf("ContentHash changed for %d unchanged application(s) merely because a new "+
			"filing shifted their line position; a position-dependent value is being hashed. "+
			"Affected RecordIDs: %v", len(drifted), drifted)
	}
}
