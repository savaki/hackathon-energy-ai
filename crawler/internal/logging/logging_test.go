package logging_test

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"strings"
	"sync"
	"testing"

	"github.com/matt/energy-crawler/internal/core"
	"github.com/matt/energy-crawler/internal/logging"
)

func decode(t *testing.T, b []byte) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("log line is not JSON: %v (%q)", err, b)
	}
	return m
}

func TestLogger_levels_emitTheExpectedLevelAndMessage(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		emit  func(core.Logger)
		level string
	}{
		{"debug", func(l core.Logger) { l.Debug("m") }, "DEBUG"},
		{"info", func(l core.Logger) { l.Info("m") }, "INFO"},
		{"warn", func(l core.Logger) { l.Warn("m") }, "WARN"},
		{"error", func(l core.Logger) { l.Error("m") }, "ERROR"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var buf bytes.Buffer
			tc.emit(logging.JSON(&buf, slog.LevelDebug))

			rec := decode(t, buf.Bytes())
			if rec["level"] != tc.level {
				t.Errorf("level = %v, want %v", rec["level"], tc.level)
			}
			if rec["msg"] != "m" {
				t.Errorf("msg = %v, want m", rec["msg"])
			}
		})
	}
}

func TestLogger_args_becomeStructuredFields(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	logging.JSON(&buf, slog.LevelInfo).Info("fetched", "source", "ercot.gis", "bytes", 1234)

	rec := decode(t, buf.Bytes())
	if rec["source"] != "ercot.gis" {
		t.Errorf("source = %v, want ercot.gis", rec["source"])
	}
	if rec["bytes"] != float64(1234) {
		t.Errorf("bytes = %v, want 1234", rec["bytes"])
	}
}

func TestLogger_With_addsFieldsToEveryRecordAndDoesNotMutateParent(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	parent := logging.JSON(&buf, slog.LevelInfo)
	child := parent.With("job_id", "abc123")

	child.Info("one")
	child.Warn("two")
	parent.Info("three")

	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	if len(lines) != 3 {
		t.Fatalf("got %d lines, want 3: %q", len(lines), buf.String())
	}
	for i, line := range lines[:2] {
		if rec := decode(t, []byte(line)); rec["job_id"] != "abc123" {
			t.Errorf("line %d job_id = %v, want abc123", i, rec["job_id"])
		}
	}
	if rec := decode(t, []byte(lines[2])); rec["job_id"] != nil {
		t.Errorf("parent logger leaked child field job_id = %v", rec["job_id"])
	}
}

func TestLogger_With_noArgsReturnsAnEquivalentLogger(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	logging.JSON(&buf, slog.LevelInfo).With().Info("m")

	if rec := decode(t, buf.Bytes()); rec["msg"] != "m" {
		t.Fatalf("msg = %v, want m", rec["msg"])
	}
}

func TestLogger_belowThreshold_isDropped(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	log := logging.JSON(&buf, slog.LevelWarn)
	log.Debug("dropped")
	log.Info("dropped")
	log.Warn("kept")

	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	if len(lines) != 1 {
		t.Fatalf("got %d lines, want 1: %q", len(lines), buf.String())
	}
	if rec := decode(t, []byte(lines[0])); rec["msg"] != "kept" {
		t.Fatalf("msg = %v, want kept", rec["msg"])
	}
}

// AddSource must point at the caller, not at the adapter. If this regresses,
// every production log line blames logging.go and stops being useful.
func TestLogger_source_pointsAtCallerNotAdapter(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	h := slog.NewJSONHandler(&buf, &slog.HandlerOptions{AddSource: true, Level: slog.LevelDebug})
	logging.New(slog.New(h)).Info("m")

	rec := decode(t, buf.Bytes())
	src, ok := rec["source"].(map[string]any)
	if !ok {
		t.Fatalf("no source in record: %v", rec)
	}
	file, _ := src["file"].(string)
	if !strings.HasSuffix(file, "logging_test.go") {
		t.Fatalf("source file = %q, want the calling test file", file)
	}
}

func TestText_writesKeyValuePairs(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	logging.Text(&buf, slog.LevelInfo).Info("hello", "k", "v")

	if got := buf.String(); !strings.Contains(got, "msg=hello") || !strings.Contains(got, "k=v") {
		t.Fatalf("text output = %q, want msg=hello and k=v", got)
	}
}

func TestNew_nilSlogLoggerDiscardsInsteadOfPanicking(t *testing.T) {
	t.Parallel()

	log := logging.New(nil)
	log.Info("no panic")
	log.With("k", "v").Error("still no panic")
}

func TestDiscard_producesNoOutputAndSurvivesConcurrentUse(t *testing.T) {
	t.Parallel()

	log := logging.Discard()

	var wg sync.WaitGroup
	wg.Add(8)
	for i := range 8 {
		go func() {
			defer wg.Done()
			for range 50 {
				log.With("worker", i).Info("tick", "n", i)
			}
		}()
	}
	wg.Wait()
}

func TestLogger_Slog_exposesUnderlyingLogger(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	inner := slog.New(slog.NewJSONHandler(&buf, nil))
	if got := logging.New(inner).Slog(); got != inner {
		t.Fatalf("Slog() = %p, want %p", got, inner)
	}
}
