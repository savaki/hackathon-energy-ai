package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
)

// awsBinary is the executable `sync` shells out to. Shelling out is deliberate:
// `aws s3 sync` already implements parallel transfer, multipart upload, resume
// and change detection, and a hand-rolled equivalent in this CLI would be a
// worse copy of it that nobody audits.
const awsBinary = "aws"

// syncExcludes are the patterns kept out of the bucket. The local object store
// writes through `*.tmp` files; uploading a half-written one would put a
// truncated artifact in the audit trail.
var syncExcludes = []string{"*.tmp"}

// syncReport is the --json shape of `crawlctl sync`.
type syncReport struct {
	// Command is the argv that was, or would be, executed.
	Command []string `json:"command"`
	// CommandLine is the same thing as a copy-pasteable shell line.
	CommandLine string `json:"command_line"`
	Source      string `json:"source"`
	Destination string `json:"destination"`
	DryRun      bool   `json:"dry_run"`
	// AWSCLIFound reports whether the aws executable is on PATH.
	AWSCLIFound bool   `json:"aws_cli_found"`
	AWSCLIPath  string `json:"aws_cli_path,omitempty"`
	// Executed reports whether the command actually ran.
	Executed bool `json:"executed"`
}

// runSync implements `crawlctl sync`.
func runSync(ctx context.Context, a *app, args []string) error {
	fs := a.newFlagSet("sync")
	var (
		bucket = fs.String("bucket", "", "destination S3 bucket, with or without the s3:// scheme (required)")
		dryRun = fs.Bool("dry-run", false, "print the command instead of running it")
	)
	fs.Usage = func() {
		fmt.Fprint(a.stderr, "Usage: crawlctl sync --bucket=BUCKET [flags]\n\n"+
			"Copy the local object store to S3. The key layout is identical on both sides,\n"+
			"so this is the whole migration — there is no transformation step.\n\n"+
			"Only --data-dir is synced. The queue spool, the state database and the ERCOT\n"+
			"drop directory sit outside it on purpose: SQS and DynamoDB replace the first\n"+
			"two, and the third is operator input, not published data.\n\nFlags:\n")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return usageErrorf("sync takes no positional arguments, got %q (did you mean --bucket=%s?)",
			fs.Args(), fs.Arg(0))
	}
	if err := a.global.validate(); err != nil {
		return err
	}

	dest, err := bucketURL(*bucket)
	if err != nil {
		return err
	}

	argv := []string{awsBinary, "s3", "sync", a.global.DataDir, dest}
	for _, ex := range syncExcludes {
		argv = append(argv, "--exclude", ex)
	}

	report := syncReport{
		Command:     argv,
		CommandLine: shellQuote(argv),
		Source:      a.global.DataDir,
		Destination: dest,
		DryRun:      *dryRun,
	}
	if path, err := exec.LookPath(awsBinary); err == nil {
		report.AWSCLIFound, report.AWSCLIPath = true, path
	}

	if *dryRun {
		// A dry run must work on a machine with no AWS CLI: printing the
		// command an operator will run elsewhere is most of the point.
		if a.global.JSON {
			return a.emitJSON(report)
		}
		fmt.Fprintln(a.stdout, report.CommandLine)
		if !report.AWSCLIFound {
			fmt.Fprintf(a.stderr, "crawlctl: note: %q is not on PATH, so this command cannot be run here. %s\n",
				awsBinary, awsCLIInstallHint)
		}
		return nil
	}

	if !report.AWSCLIFound {
		// Named explicitly rather than surfacing exec's "file not found",
		// which reads like a missing data directory.
		return fmt.Errorf("the AWS CLI (%q) is not on PATH, so `aws s3 sync` cannot be run.\n"+
			"  %s\n"+
			"  Alternatively run this yourself where the CLI is installed:\n    %s",
			awsBinary, awsCLIInstallHint, report.CommandLine)
	}
	if _, err := os.Stat(a.global.DataDir); err != nil {
		return fmt.Errorf("data directory %q is not readable, so there is nothing to sync: %w",
			a.global.DataDir, err)
	}

	fmt.Fprintf(a.stderr, "crawlctl: running %s\n", report.CommandLine)
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Stdout = a.stdout
	cmd.Stderr = a.stderr
	if err := cmd.Run(); err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return fmt.Errorf("`aws s3 sync` exited %d; its output is above", exitErr.ExitCode())
		}
		return fmt.Errorf("run `aws s3 sync`: %w", err)
	}
	report.Executed = true

	if a.global.JSON {
		return a.emitJSON(report)
	}
	fmt.Fprintf(a.stdout, "synced %s to %s\n", report.Source, report.Destination)
	return nil
}

// awsCLIInstallHint points at the one-line fix.
const awsCLIInstallHint = "Install it (https://aws.amazon.com/cli/) or run the printed command elsewhere."

// bucketURL normalises a --bucket value into an s3:// URL.
func bucketURL(bucket string) (string, error) {
	b := strings.TrimSpace(bucket)
	if b == "" {
		return "", usageErrorf("sync needs --bucket")
	}
	b = strings.TrimPrefix(b, "s3://")
	b = strings.Trim(b, "/")
	if b == "" {
		return "", usageErrorf("--bucket=%q names no bucket", bucket)
	}
	if strings.ContainsAny(b, " \t\n") {
		return "", usageErrorf("--bucket=%q contains whitespace", bucket)
	}
	return "s3://" + b, nil
}

// shellQuote renders argv as a copy-pasteable shell command, quoting only the
// arguments that need it.
func shellQuote(argv []string) string {
	parts := make([]string, len(argv))
	for i, a := range argv {
		if a == "" || strings.ContainsAny(a, " \t\n\"'*?[]$`\\") {
			parts[i] = "'" + strings.ReplaceAll(a, "'", `'\''`) + "'"
			continue
		}
		parts[i] = a
	}
	return strings.Join(parts, " ")
}
