// Command crawlctl drives the crawler fleet from a laptop.
//
// It is the local equivalent of the deployed system: `crawlctl seed` fills the
// work queue the way EventBridge does, and `crawlctl run` drains it with a
// worker pool the way Lambda consumes SQS. Both resolve sources through the
// same registry the Lambda worker uses (internal/sources/all), so the two
// binaries cannot disagree about which crawlers exist.
//
// # Subcommands
//
//	sources   list registered crawlers, their robots posture and default enablement
//	seed      enqueue seed jobs from the registry
//	run       drain the queue with a worker pool
//	ls        list object-store keys under a prefix
//	inspect   read one object from the store
//	stats     queue depth, dead-letter count and records emitted per source
//	sync      print or execute the `aws s3 sync ./data s3://bucket` migration
//
// # Global flags
//
// Global flags may appear before or after the subcommand:
//
//	crawlctl --data-dir=./data run --workers=8
//	crawlctl run --data-dir=./data --workers=8
//
// # Robots-restricted sources
//
// Sources whose publisher disallows automated access are registered but
// excluded from a default run. Including one takes both --include-restricted
// and naming it with --source, and a skip is always reported on stderr: a
// silent skip is indistinguishable from a source that had no new work, which is
// the failure mode this project exists to avoid.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
)

// Exit codes. They are stable so a wrapper script can distinguish a usage
// mistake from a crawl failure.
const (
	// exitOK reports success.
	exitOK = 0
	// exitError reports that the command ran and failed.
	exitError = 1
	// exitUsage reports that the command line could not be understood.
	exitUsage = 2
)

// errUsage marks an error as a command-line mistake rather than a run failure,
// so main can choose the right exit code without string matching.
var errUsage = errors.New("usage")

// usageErrorf returns an error that main reports with exitUsage.
func usageErrorf(format string, args ...any) error {
	return fmt.Errorf("%w: %s", errUsage, fmt.Sprintf(format, args...))
}

// env is the process environment a command run against. Every dependency on
// the outside world that a test needs to control arrives through it, so the
// whole CLI is exercisable without touching process state.
type env struct {
	args   []string // arguments after the program name
	stdout io.Writer
	stderr io.Writer
	getenv func(string) string
}

func main() {
	// Signal handling belongs to the process, not to a command: `run` needs a
	// context that cancels on SIGINT, and every other command benefits from
	// the same interruptibility for free.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	os.Exit(dispatch(ctx, env{
		args:   os.Args[1:],
		stdout: os.Stdout,
		stderr: os.Stderr,
		getenv: os.Getenv,
	}))
}

// dispatch parses global flags, resolves the subcommand and runs it, returning
// the process exit code. It is the whole of main's behaviour and is separated
// from main so tests can drive it.
func dispatch(ctx context.Context, e env) int {
	cfg := defaultGlobalConfig()

	root := flag.NewFlagSet("crawlctl", flag.ContinueOnError)
	root.SetOutput(e.stderr)
	root.Usage = func() { printUsage(e.stderr, root) }
	cfg.register(root)

	if err := root.Parse(e.args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return exitOK
		}
		return exitUsage
	}

	rest := root.Args()
	if len(rest) == 0 {
		printUsage(e.stderr, root)
		return exitUsage
	}

	name, args := rest[0], rest[1:]
	cmd, ok := lookupCommand(name)
	if !ok {
		fmt.Fprintf(e.stderr, "crawlctl: unknown subcommand %q\n\n", name)
		printUsage(e.stderr, root)
		return exitUsage
	}

	a := &app{env: e, global: cfg}
	if err := cmd.run(ctx, a, args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return exitOK
		}
		// A cancelled context is what SIGINT looks like from inside. Report it
		// as an interruption rather than a failure so a deliberate Ctrl-C is
		// not mistaken for a crawl that broke.
		if errors.Is(err, context.Canceled) && ctx.Err() != nil {
			fmt.Fprintln(e.stderr, "crawlctl: interrupted")
			return exitError
		}
		fmt.Fprintf(e.stderr, "crawlctl %s: %v\n", name, err)
		if errors.Is(err, errUsage) {
			return exitUsage
		}
		return exitError
	}
	return exitOK
}

// app is the resolved invocation: the process environment plus the global
// configuration every subcommand shares.
type app struct {
	env
	global *globalConfig
}

// command is one subcommand.
type command struct {
	name string
	// summary is the one-line description printed by the top-level usage.
	summary string
	// run parses args with its own FlagSet and executes.
	run func(ctx context.Context, a *app, args []string) error
}

// commands is the subcommand table, in the order the usage prints them:
// roughly the order an operator meets them.
var commands = []command{
	{"sources", "list registered crawlers, their robots posture and default enablement", runSources},
	{"seed", "enqueue seed jobs from the registry", runSeed},
	{"run", "drain the queue with a worker pool until empty", runRun},
	{"ls", "list object-store keys under a prefix", runLs},
	{"inspect", "read one object from the store", runInspect},
	{"stats", "queue depth, dead-letter count and records emitted per source", runStats},
	{"sync", "print or execute the `aws s3 sync` migration to S3", runSync},
}

// lookupCommand resolves a subcommand by exact name.
func lookupCommand(name string) (command, bool) {
	for _, c := range commands {
		if c.name == name {
			return c, true
		}
	}
	return command{}, false
}

// printUsage writes the top-level help.
func printUsage(w io.Writer, root *flag.FlagSet) {
	fmt.Fprint(w, `crawlctl — drive the energy-data crawler fleet locally.

Usage:
  crawlctl [global flags] <subcommand> [flags]

Subcommands:
`)
	for _, c := range commands {
		fmt.Fprintf(w, "  %-9s %s\n", c.name, c.summary)
	}
	fmt.Fprint(w, "\nGlobal flags (accepted before or after the subcommand):\n")
	root.PrintDefaults()
	fmt.Fprintf(w, `
Robots-restricted sources are registered but excluded from default runs. To
include one, pass both --include-restricted and --source=<name>; the skip is
always reported on stderr so it can never be mistaken for "no work".

ERCOT note: %s
`, sanctionedAutomationNote())
}

// newFlagSet builds a subcommand FlagSet that also accepts the global flags, so
// that `crawlctl run --data-dir=X` works as well as `crawlctl --data-dir=X run`.
//
// The global flags are re-registered with the already-parsed values as their
// defaults, which is what makes the two orderings equivalent: a value given
// before the subcommand survives unless the subcommand's own parse overrides it.
func (a *app) newFlagSet(name string) *flag.FlagSet {
	fs := flag.NewFlagSet("crawlctl "+name, flag.ContinueOnError)
	fs.SetOutput(a.stderr)
	a.global.register(fs)
	return fs
}
