package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/matt/energy-crawler/internal/sources/ercot"
	"github.com/matt/energy-crawler/internal/sources/tceq"
)

func TestDispatch_usageAndUnknownSubcommands(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		args      []string
		wantCode  int
		stderrHas string
	}{
		{name: "no arguments prints usage", args: nil, wantCode: exitUsage, stderrHas: "Subcommands:"},
		{name: "unknown subcommand", args: []string{"frobnicate"}, wantCode: exitUsage, stderrHas: "unknown subcommand"},
		{name: "help exits cleanly", args: []string{"-h"}, wantCode: exitOK, stderrHas: "crawlctl"},
		{name: "unknown global flag", args: []string{"--nope"}, wantCode: exitUsage, stderrHas: "flag provided but not defined"},
		{name: "bad backend", args: []string{"--backend=azure", "sources"}, wantCode: exitUsage, stderrHas: "--backend"},
		{name: "bad log level", args: []string{"--log-level=shout", "sources"}, wantCode: exitUsage, stderrHas: "--log-level"},
		{name: "positional argument to sources", args: []string{"sources", "extra"}, wantCode: exitUsage, stderrHas: "no positional arguments"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			code, _, stderr := runCLI(t, nil, tt.args...)
			if code != tt.wantCode {
				t.Errorf("exit code = %d, want %d (stderr: %s)", code, tt.wantCode, stderr)
			}
			if !strings.Contains(stderr, tt.stderrHas) {
				t.Errorf("stderr = %q, want it to contain %q", stderr, tt.stderrHas)
			}
		})
	}
}

func TestSources_listsRobotsPostureAndDefaultEnablement(t *testing.T) {
	t.Parallel()

	code, stdout, stderr := runCLI(t, nil, "sources")
	if code != exitOK {
		t.Fatalf("exit code = %d, want 0 (stderr: %s)", code, stderr)
	}
	for _, want := range []string{"SOURCE", "ROBOTS", "DEFAULT RUN", ercot.Source, tceq.NSRName} {
		if !strings.Contains(stdout, want) {
			t.Errorf("output does not contain %q:\n%s", want, stdout)
		}
	}
	// The restriction has to be legible, not inferable.
	if !strings.Contains(stdout, "restricted") || !strings.Contains(stdout, "excluded") {
		t.Errorf("output does not label the restricted, excluded source:\n%s", stdout)
	}
}

func TestSources_jsonOutputIsOneParseableDocument(t *testing.T) {
	t.Parallel()

	code, stdout, stderr := runCLI(t, nil, "--json", "sources")
	if code != exitOK {
		t.Fatalf("exit code = %d, want 0 (stderr: %s)", code, stderr)
	}

	var doc struct {
		Sources []struct {
			Name           string `json:"name"`
			Restricted     bool   `json:"robots_restricted"`
			DefaultEnabled bool   `json:"default_enabled"`
			Seeds          int    `json:"seeds"`
		} `json:"sources"`
	}
	if err := json.Unmarshal([]byte(stdout), &doc); err != nil {
		t.Fatalf("stdout is not valid JSON: %v\n%s", err, stdout)
	}
	// Compared against the registry rather than a literal so that adding a
	// source does not require editing a magic number, while a source that
	// fails to reach the JSON output still fails the test.
	if want := len(realRegistry(t).Names()); len(doc.Sources) != want {
		t.Errorf("got %d sources in --json output, want %d (every registered source must be listed)",
			len(doc.Sources), want)
	}
	byName := map[string]bool{}
	for _, s := range doc.Sources {
		byName[s.Name] = s.DefaultEnabled
		if s.Seeds < 1 {
			t.Errorf("%s reports %d seeds, want at least 1", s.Name, s.Seeds)
		}
	}
	if byName[tceq.NSRName] {
		t.Errorf("%s is default-enabled in JSON output, want excluded", tceq.NSRName)
	}
	if !byName[ercot.Source] {
		t.Errorf("%s is not default-enabled in JSON output; its drop ingest is compliant", ercot.Source)
	}
}

// Global flags must work in either position, or every documented example
// becomes position-sensitive folklore.
func TestGlobalFlags_acceptedBeforeOrAfterTheSubcommand(t *testing.T) {
	t.Parallel()

	for _, args := range [][]string{
		{"--json", "sources"},
		{"sources", "--json"},
	} {
		code, stdout, stderr := runCLI(t, nil, args...)
		if code != exitOK {
			t.Fatalf("%v: exit code = %d (stderr: %s)", args, code, stderr)
		}
		if !json.Valid([]byte(stdout)) {
			t.Errorf("%v: --json did not take effect:\n%s", args, stdout)
		}
	}
}

func TestSeed_dryRunEnqueuesNothing(t *testing.T) {
	t.Parallel()

	dirs := localDirs(t)
	args := append(append([]string{}, dirs...), "seed", "--source=puct.daily", "--dry-run")
	code, stdout, stderr := runCLI(t, nil, args...)
	if code != exitOK {
		t.Fatalf("exit code = %d, want 0 (stderr: %s)", code, stderr)
	}
	if !strings.Contains(stdout, "would enqueue") {
		t.Errorf("output does not say it was a dry run:\n%s", stdout)
	}

	// Nothing may have been written: a dry run that creates a spool has already
	// changed the thing it promised not to.
	queueDir := strings.TrimPrefix(dirs[1], "--queue-dir=")
	if entries, err := os.ReadDir(filepath.Join(queueDir, "jobs")); err == nil && len(entries) > 0 {
		t.Errorf("dry run left %d job(s) in the spool", len(entries))
	}
}

// A dry run that ignores a bad global flag would describe a plan the real run
// could not carry out.
func TestSeed_dryRunStillValidatesGlobalFlags(t *testing.T) {
	t.Parallel()

	args := append(append([]string{}, localDirs(t)...), "--backend=azure", "seed", "--dry-run")
	code, _, stderr := runCLI(t, nil, args...)
	if code != exitUsage {
		t.Errorf("exit code = %d, want %d", code, exitUsage)
	}
	if !strings.Contains(stderr, "--backend") {
		t.Errorf("stderr does not name the bad flag: %q", stderr)
	}
}

// An empty listing must marshal as [] rather than null: a consumer should not
// have to distinguish "no keys" from "field absent".
func TestLs_emptyJSONListingIsAnArrayNotNull(t *testing.T) {
	t.Parallel()

	args := append(append([]string{}, localDirs(t)...), "--json", "ls", "--prefix=records/")
	code, stdout, stderr := runCLI(t, nil, args...)
	if code != exitOK {
		t.Fatalf("exit code = %d (stderr: %s)", code, stderr)
	}
	if !strings.Contains(stdout, `"keys": []`) {
		t.Errorf("empty listing did not emit an empty array:\n%s", stdout)
	}
}

func TestSeed_restrictedSourceIsRefusedAndTheReasonIsPrinted(t *testing.T) {
	t.Parallel()

	args := append(append([]string{}, localDirs(t)...), "seed", "--source="+tceq.NSRName, "--dry-run")
	code, _, stderr := runCLI(t, nil, args...)

	if code == exitOK {
		t.Error("seeding a restricted source succeeded; it must be excluded without --include-restricted")
	}
	if !strings.Contains(stderr, tceq.NSRName) || !strings.Contains(stderr, "--include-restricted") {
		t.Errorf("stderr does not explain the exclusion:\n%s", stderr)
	}
}

func TestSeed_restrictedSourceIsIncludedWithBothTheFlagAndTheName(t *testing.T) {
	t.Parallel()

	args := append(append([]string{}, localDirs(t)...),
		"seed", "--source="+tceq.NSRName, "--include-restricted", "--dry-run")
	code, stdout, stderr := runCLI(t, nil, args...)

	if code != exitOK {
		t.Fatalf("exit code = %d, want 0 (stderr: %s)", code, stderr)
	}
	if !strings.Contains(stdout, tceq.NSRName) {
		t.Errorf("stdout does not list a seed job for %s:\n%s", tceq.NSRName, stdout)
	}
	// Including it must still be announced.
	if !strings.Contains(stderr, "robots-restricted") {
		t.Errorf("stderr does not warn that a restricted source was included:\n%s", stderr)
	}
}

func TestSeed_andStatsAgreeOnQueueDepth(t *testing.T) {
	t.Parallel()

	dirs := localDirs(t)
	seedArgs := append(append([]string{}, dirs...), "seed", "--source=puct.docket")
	if code, _, stderr := runCLI(t, nil, seedArgs...); code != exitOK {
		t.Fatalf("seed exit code = %d (stderr: %s)", code, stderr)
	}

	statsArgs := append(append([]string{}, dirs...), "--json", "stats")
	code, stdout, stderr := runCLI(t, nil, statsArgs...)
	if code != exitOK {
		t.Fatalf("stats exit code = %d (stderr: %s)", code, stderr)
	}

	var doc statsReport
	if err := json.Unmarshal([]byte(stdout), &doc); err != nil {
		t.Fatalf("stats output is not valid JSON: %v\n%s", err, stdout)
	}
	if !doc.Queue.Available {
		t.Fatalf("queue stats unavailable on the local backend: %s", doc.Queue.Reason)
	}
	if doc.Queue.Pending != 1 {
		t.Errorf("pending = %d, want the one seed job just enqueued", doc.Queue.Pending)
	}
	if doc.Queue.Dead != 0 {
		t.Errorf("dead = %d, want 0", doc.Queue.Dead)
	}
}

func TestLs_andInspect_reportAMissingObjectClearly(t *testing.T) {
	t.Parallel()

	dirs := localDirs(t)

	lsArgs := append(append([]string{}, dirs...), "ls", "--prefix=records/")
	code, stdout, stderr := runCLI(t, nil, lsArgs...)
	if code != exitOK {
		t.Fatalf("ls exit code = %d (stderr: %s)", code, stderr)
	}
	if strings.TrimSpace(stdout) != "" {
		t.Errorf("ls on an empty store printed %q", stdout)
	}
	if !strings.Contains(stderr, "no objects") {
		t.Errorf("ls on an empty store said nothing on stderr: %q", stderr)
	}

	inspectArgs := append(append([]string{}, dirs...), "inspect", "--key=records/nope.jsonl.gz")
	code, _, stderr = runCLI(t, nil, inspectArgs...)
	if code != exitError {
		t.Errorf("inspect of a missing key exit code = %d, want %d", code, exitError)
	}
	if !strings.Contains(stderr, "records/nope.jsonl.gz") {
		t.Errorf("stderr does not name the missing key: %q", stderr)
	}
}

func TestInspect_requiresAKey(t *testing.T) {
	t.Parallel()

	args := append(append([]string{}, localDirs(t)...), "inspect")
	code, _, stderr := runCLI(t, nil, args...)
	if code != exitUsage {
		t.Errorf("exit code = %d, want %d", code, exitUsage)
	}
	if !strings.Contains(stderr, "--key") {
		t.Errorf("stderr does not name the missing flag: %q", stderr)
	}
}

func TestAWSBackend_namesEveryMissingEnvironmentVariableAtOnce(t *testing.T) {
	t.Parallel()

	args := append(append([]string{}, localDirs(t)...), "--backend=aws", "ls")
	code, _, stderr := runCLI(t, map[string]string{}, args...)
	if code != exitUsage {
		t.Errorf("exit code = %d, want %d", code, exitUsage)
	}
	for _, want := range []string{envArtifactBucket, envStateTable, envQueueURL} {
		if !strings.Contains(stderr, want) {
			t.Errorf("stderr does not mention %s: %q", want, stderr)
		}
	}
}
