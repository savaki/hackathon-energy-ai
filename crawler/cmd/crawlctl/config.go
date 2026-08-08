package main

import (
	"flag"
	"fmt"
	"log/slog"
	"net/mail"
	"strings"

	"github.com/matt/energy-crawler/internal/fetch"
	queuelocal "github.com/matt/energy-crawler/internal/queue/local"
	"github.com/matt/energy-crawler/internal/sources/all"
	"github.com/matt/energy-crawler/internal/sources/ercot"
	"github.com/matt/energy-crawler/internal/state/sqlite"
	storelocal "github.com/matt/energy-crawler/internal/store/local"
)

// Backend names for --backend.
const (
	// backendLocal runs against the filesystem, the on-disk queue spool and
	// SQLite. It is the default and needs no AWS credentials.
	backendLocal = "local"
	// backendAWS runs against S3, SQS and DynamoDB using the ambient AWS
	// credential chain.
	backendAWS = "aws"
)

// Environment variables. They are deliberately the same names cmd/lambda-worker
// uses (see its config.go), so the two binaries can be pointed at one
// deployment without a translation table, and so a grep for the variable finds
// every consumer.
const (
	envArtifactBucket = "ARTIFACT_BUCKET"
	envStateTable     = "STATE_TABLE"
	envQueueURL       = "QUEUE_URL"
	envContactEmail   = "CONTACT_EMAIL"
	envContactURL     = "CONTACT_URL"
	envUserAgent      = "USER_AGENT"
	envLogLevel       = "LOG_LEVEL"
	envDropDir        = "ERCOT_DROP_DIR"
)

// defaultContactURL is the project URL used in the User-Agent when the
// environment supplies no override. It matches cmd/lambda-worker's default.
const defaultContactURL = "https://github.com/matt/energy-crawler"

// globalConfig holds the flags every subcommand shares.
type globalConfig struct {
	// DataDir is the object-store root. It is the directory `crawlctl sync`
	// uploads, so nothing that is not an artifact or a record belongs in it.
	DataDir string
	// QueueDir is the local queue spool root. Deliberately outside DataDir:
	// SQS replaces it in AWS and it must never reach the artifact bucket.
	QueueDir string
	// StateDB is the SQLite state-store path.
	StateDB string
	// DropDir is the ERCOT drop directory a human fills with monthly
	// workbooks. Also outside DataDir, for the same reason.
	DropDir string
	// Backend selects local or AWS adapters.
	Backend string
	// UserAgent overrides the fetch client's User-Agent.
	UserAgent string
	// LogLevel is debug, info, warn or error.
	LogLevel string
	// JSON switches output to machine-readable JSON.
	JSON bool
}

// defaultGlobalConfig returns the configuration before flags and environment
// are applied. The defaults are the adapters' own, so `crawlctl` and a bare
// adapter agree on where things live.
func defaultGlobalConfig() *globalConfig {
	return &globalConfig{
		DataDir:  storelocal.DefaultRoot,
		QueueDir: queuelocal.DefaultRoot,
		StateDB:  sqlite.DefaultPath,
		DropDir:  ercot.DefaultDropDir,
		Backend:  backendLocal,
		LogLevel: "info",
	}
}

// register binds the global flags to fs, using the current values as defaults.
//
// Using the current values rather than fixed constants is what lets the same
// flags be given before or after the subcommand: the root FlagSet parses first
// and its result becomes the subcommand FlagSet's default.
func (c *globalConfig) register(fs *flag.FlagSet) {
	fs.StringVar(&c.DataDir, "data-dir", c.DataDir, "object-store root; the `directory` that crawlctl sync uploads")
	fs.StringVar(&c.QueueDir, "queue-dir", c.QueueDir, "local queue spool root")
	fs.StringVar(&c.StateDB, "state-db", c.StateDB, "SQLite state-store path")
	fs.StringVar(&c.DropDir, "drop-dir", c.DropDir, "ERCOT drop directory for manually downloaded workbooks")
	fs.StringVar(&c.Backend, "backend", c.Backend, "adapter backend: local|aws")
	fs.StringVar(&c.UserAgent, "user-agent", c.UserAgent, "HTTP User-Agent (must carry a real contact address)")
	fs.StringVar(&c.LogLevel, "log-level", c.LogLevel, "log level: debug|info|warn|error")
	fs.BoolVar(&c.JSON, "json", c.JSON, "emit machine-readable JSON instead of text")
}

// validate checks the values that can be checked without touching the
// filesystem, reporting every problem at once rather than one per invocation.
func (c *globalConfig) validate() error {
	var problems []string
	switch c.Backend {
	case backendLocal, backendAWS:
	default:
		problems = append(problems, fmt.Sprintf("--backend=%q is not %q or %q", c.Backend, backendLocal, backendAWS))
	}
	if _, err := parseLogLevel(c.LogLevel); err != nil {
		problems = append(problems, err.Error())
	}
	if len(problems) > 0 {
		return usageErrorf("%s", strings.Join(problems, "; "))
	}
	return nil
}

// parseLogLevel maps a --log-level value to a slog level.
func parseLogLevel(s string) (slog.Level, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "debug":
		return slog.LevelDebug, nil
	case "", "info":
		return slog.LevelInfo, nil
	case "warn", "warning":
		return slog.LevelWarn, nil
	case "error":
		return slog.LevelError, nil
	default:
		return 0, fmt.Errorf("--log-level=%q is not debug, info, warn or error", s)
	}
}

// resolveUserAgent decides the User-Agent for this invocation, preferring the
// flag, then USER_AGENT, then a string built from CONTACT_EMAIL and CONTACT_URL.
//
// It returns the agent and, when the result carries no usable contact address,
// a warning to print. It does not fail: most crawlctl subcommands make no
// requests at all, and refusing to run `inspect` because no contact address is
// configured would be theatre. The commands that can reach the network print
// the warning; see warnAboutUserAgent.
func (a *app) resolveUserAgent() (agent string, warning string) {
	if ua := strings.TrimSpace(a.global.UserAgent); ua != "" {
		return ua, contactWarning(ua)
	}
	if ua := strings.TrimSpace(a.getenv(envUserAgent)); ua != "" {
		return ua, contactWarning(ua)
	}

	email := strings.TrimSpace(a.getenv(envContactEmail))
	if email == "" {
		return fetch.DefaultUserAgent, contactWarning(fetch.DefaultUserAgent)
	}
	url := strings.TrimSpace(a.getenv(envContactURL))
	if url == "" {
		url = defaultContactURL
	}
	ua := fmt.Sprintf("EnergyDataCrawler/1.0 (+%s; contact: %s)", url, email)
	return ua, contactWarning(ua)
}

// contactWarning returns a warning when a User-Agent carries no address a
// publisher could actually reach.
//
// The RFC 2606 .invalid TLD is the tell: internal/fetch's default deliberately
// uses it so that shipping without a contact address is detectable rather than
// merely impolite. SEC EDGAR returns 403 without a real one.
func contactWarning(ua string) string {
	addr, ok := contactAddress(ua)
	switch {
	case !ok:
		return fmt.Sprintf("User-Agent %q carries no contact address; several sources refuse "+
			"requests without one. Set --user-agent or %s.", ua, envContactEmail)
	case strings.HasSuffix(strings.ToLower(addr), ".invalid"):
		return fmt.Sprintf("User-Agent contact address %q is an RFC 2606 .invalid placeholder, not a "+
			"monitored mailbox. Set --user-agent or %s before any networked run.", addr, envContactEmail)
	}
	return ""
}

// contactAddress extracts the "contact: …" address from a User-Agent string.
func contactAddress(ua string) (string, bool) {
	const marker = "contact:"
	i := strings.Index(strings.ToLower(ua), marker)
	if i < 0 {
		return "", false
	}
	rest := strings.TrimSpace(ua[i+len(marker):])
	rest = strings.TrimRight(rest, ")>] \t")
	if rest == "" {
		return "", false
	}
	if _, err := mail.ParseAddress(rest); err != nil {
		return rest, true // present but malformed; still worth naming
	}
	return rest, true
}

// warnAboutUserAgent prints the contact-address warning on stderr. Commands
// that can issue HTTP requests call it; commands that only read local state do
// not, so an offline run stays quiet.
func (a *app) warnAboutUserAgent() {
	if _, w := a.resolveUserAgent(); w != "" {
		fmt.Fprintf(a.stderr, "crawlctl: warning: %s\n", w)
	}
}

// registryConfig builds the source-wiring configuration from flags and
// environment.
func (a *app) registryConfig() all.Config {
	return all.Config{
		ERCOTDropDir: a.dropDir(),
		FERCAPIKey:   strings.TrimSpace(a.getenv(all.EnvFERCAPIKey)),
	}
}

// dropDir resolves the ERCOT drop directory, preferring the flag over
// ERCOT_DROP_DIR over the package default.
func (a *app) dropDir() string {
	if d := strings.TrimSpace(a.global.DropDir); d != "" && d != ercot.DefaultDropDir {
		return d
	}
	if d := strings.TrimSpace(a.getenv(envDropDir)); d != "" {
		return d
	}
	return a.global.DropDir
}

// sanctionedAutomationNote is ERCOT's compliance gap, restated for help text.
func sanctionedAutomationNote() string { return all.SanctionedAutomationNote }
