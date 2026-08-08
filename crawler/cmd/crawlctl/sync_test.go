package main

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func TestBucketURL_normalisation(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		in      string
		want    string
		wantErr bool
	}{
		{name: "bare name", in: "energy-crawler-prod", want: "s3://energy-crawler-prod"},
		{name: "already a url", in: "s3://energy-crawler-prod", want: "s3://energy-crawler-prod"},
		{name: "trailing slash", in: "s3://energy-crawler-prod/", want: "s3://energy-crawler-prod"},
		{name: "surrounding space", in: "  bucket  ", want: "s3://bucket"},
		{name: "empty", in: "", wantErr: true},
		{name: "scheme only", in: "s3://", wantErr: true},
		{name: "embedded space", in: "two words", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := bucketURL(tt.in)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("bucketURL(%q) = %q, want an error", tt.in, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("bucketURL(%q): %v", tt.in, err)
			}
			if got != tt.want {
				t.Errorf("bucketURL(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

func TestShellQuote_quotesOnlyWhatNeedsIt(t *testing.T) {
	t.Parallel()

	got := shellQuote([]string{"aws", "s3", "sync", "./data", "s3://b", "--exclude", "*.tmp"})
	want := "aws s3 sync ./data s3://b --exclude '*.tmp'"
	if got != want {
		t.Errorf("shellQuote = %q, want %q", got, want)
	}
	// A glob left unquoted would be expanded by the operator's shell and would
	// not reach the AWS CLI as an --exclude pattern at all.
	if strings.Contains(got, " *.tmp") {
		t.Error("the glob was left unquoted")
	}
}

func TestSync_dryRunEmitsTheExactMigrationCommand(t *testing.T) {
	t.Parallel()

	code, stdout, stderr := runCLI(t, nil, "--data-dir=./data", "sync", "--bucket=energy-crawler-prod", "--dry-run")
	if code != exitOK {
		t.Fatalf("exit code = %d, want 0 (stderr: %s)", code, stderr)
	}
	want := "aws s3 sync ./data s3://energy-crawler-prod --exclude '*.tmp'"
	if got := strings.TrimSpace(stdout); got != want {
		t.Errorf("dry run printed\n  %q\nwant\n  %q", got, want)
	}
}

func TestSync_dryRunJSONCarriesTheArgvAndDoesNotExecute(t *testing.T) {
	t.Parallel()

	code, stdout, stderr := runCLI(t, nil, "--json", "--data-dir=./data", "sync", "--bucket=b", "--dry-run")
	if code != exitOK {
		t.Fatalf("exit code = %d, want 0 (stderr: %s)", code, stderr)
	}
	var doc syncReport
	if err := json.Unmarshal([]byte(stdout), &doc); err != nil {
		t.Fatalf("stdout is not valid JSON: %v\n%s", err, stdout)
	}
	want := []string{"aws", "s3", "sync", "./data", "s3://b", "--exclude", "*.tmp"}
	if !slices.Equal(doc.Command, want) {
		t.Errorf("Command = %q, want %q", doc.Command, want)
	}
	if !doc.DryRun {
		t.Error("DryRun = false on a --dry-run invocation")
	}
	if doc.Executed {
		t.Error("Executed = true on a --dry-run invocation")
	}
	if doc.Source != "./data" || doc.Destination != "s3://b" {
		t.Errorf("Source/Destination = %q/%q, want ./data and s3://b", doc.Source, doc.Destination)
	}
}

// The migration syncs only --data-dir. The queue spool, the state database and
// the ERCOT drop directory sit outside it and must never reach the bucket.
func TestSync_syncsOnlyTheDataDirectory(t *testing.T) {
	t.Parallel()

	code, stdout, _ := runCLI(t, nil,
		"--data-dir=./data", "--queue-dir=./var/queue", "--state-db=./var/state.db",
		"--drop-dir=./drop/ercot", "sync", "--bucket=b", "--dry-run")
	if code != exitOK {
		t.Fatalf("exit code = %d", code)
	}
	for _, forbidden := range []string{"var/queue", "state.db", "drop/ercot"} {
		if strings.Contains(stdout, forbidden) {
			t.Errorf("the sync command includes %q, which must stay out of the bucket:\n%s",
				forbidden, stdout)
		}
	}
}

func TestSync_requiresABucket(t *testing.T) {
	t.Parallel()

	code, _, stderr := runCLI(t, nil, "sync", "--dry-run")
	if code != exitUsage {
		t.Errorf("exit code = %d, want %d", code, exitUsage)
	}
	if !strings.Contains(stderr, "--bucket") {
		t.Errorf("stderr does not name the missing flag: %q", stderr)
	}
}

// A missing AWS CLI must be named, not surfaced as an opaque exec failure.
func TestSync_missingAWSCLIIsReportedClearly(t *testing.T) {
	// Not parallel: it manipulates PATH, which exec.LookPath reads from the
	// process environment rather than from env.getenv.
	t.Setenv("PATH", t.TempDir())

	code, _, stderr := runCLI(t, nil, "--data-dir=./data", "sync", "--bucket=b")
	if code != exitError {
		t.Fatalf("exit code = %d, want %d", code, exitError)
	}
	if !strings.Contains(stderr, "not on PATH") {
		t.Errorf("stderr does not say the AWS CLI is missing: %q", stderr)
	}
	// It must still show the command, so the operator can run it elsewhere.
	if !strings.Contains(stderr, "aws s3 sync") {
		t.Errorf("stderr does not print the command to run elsewhere: %q", stderr)
	}
}

// A dry run is a documentation tool and must work without the AWS CLI present.
func TestSync_dryRunWorksWithoutTheAWSCLI(t *testing.T) {
	t.Setenv("PATH", t.TempDir())

	code, stdout, stderr := runCLI(t, nil, "--data-dir=./data", "sync", "--bucket=b", "--dry-run")
	if code != exitOK {
		t.Fatalf("exit code = %d, want 0 (stderr: %s)", code, stderr)
	}
	if !strings.Contains(stdout, "aws s3 sync ./data s3://b") {
		t.Errorf("dry run did not print the command: %q", stdout)
	}
	if !strings.Contains(stderr, "not on PATH") {
		t.Errorf("dry run did not note that the command cannot be run here: %q", stderr)
	}
}
