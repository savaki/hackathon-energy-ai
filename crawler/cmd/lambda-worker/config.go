package main

import (
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/matt/energy-crawler/internal/fetch"
)

// Environment variable names. They are constants rather than inline strings so
// that the Terraform in deploy/ and this package can be diffed against each
// other by grep.
const (
	// EnvArtifactBucket names the S3 bucket holding raw artifacts and records.
	EnvArtifactBucket = "ARTIFACT_BUCKET"
	// EnvStateTable names the DynamoDB state table.
	EnvStateTable = "STATE_TABLE"
	// EnvQueueURL is the queue follow-on jobs are enqueued to by default.
	EnvQueueURL = "QUEUE_URL"
	// EnvQueueRoutes optionally routes follow-on jobs for particular sources to
	// other queues. See ParseQueueRoutes.
	EnvQueueRoutes = "QUEUE_ROUTES"
	// EnvContactEmail is the monitored address advertised in the User-Agent.
	EnvContactEmail = "CONTACT_EMAIL"
	// EnvContactURL is the project URL advertised in the User-Agent.
	EnvContactURL = "CONTACT_URL"
	// EnvUserAgent overrides the whole User-Agent string.
	EnvUserAgent = "USER_AGENT"
	// EnvDeadlineMargin is how much of the Lambda's remaining time to hold back.
	EnvDeadlineMargin = "DEADLINE_MARGIN"
	// EnvMaxRequeues caps how many times one job may be re-enqueued for running
	// out of time.
	EnvMaxRequeues = "MAX_REQUEUES"
	// EnvHostRates overrides per-host politeness. See ParseHostRates.
	EnvHostRates = "HOST_RATES"
	// EnvLogLevel sets the structured-log level.
	EnvLogLevel = "LOG_LEVEL"
)

// Defaults for the optional settings.
const (
	// DefaultDeadlineMargin is how much of the Lambda's remaining time the worker
	// refuses to spend on new work.
	//
	// Twenty seconds is chosen against what the margin has to cover: finishing an
	// in-flight HTTP request, writing a multi-megabyte artifact to S3, enqueueing
	// the remainder, and returning the batch response. Being killed at the
	// timeout instead loses the batch response entirely, so every message in the
	// batch is redelivered — including the ones that already succeeded.
	DefaultDeadlineMargin = 20 * time.Second

	// DefaultMaxRequeues caps deadline-driven re-enqueues of a single job.
	//
	// Re-enqueueing produces a new SQS message with its own receive count, so the
	// redrive policy cannot retire a job that runs out of time on every
	// invocation. This counter, carried in the job's params, is what stops that
	// from becoming an infinite loop: past the cap the job is reported as a batch
	// item failure instead, and the redrive policy takes it to the dead-letter
	// queue.
	DefaultMaxRequeues = 3
)

// ErrConfig is the sentinel wrapped by every configuration failure, so a cold
// start can distinguish "the environment is wrong" from "AWS is unreachable".
var ErrConfig = errors.New("lambda-worker: invalid configuration")

// Config is the worker's fully validated environment.
type Config struct {
	// ArtifactBucket is the S3 bucket for raw artifacts and records.
	ArtifactBucket string
	// StateTable is the DynamoDB table for validators, dedupe markers and
	// checkpoints.
	StateTable string
	// QueueURL is the default queue for follow-on jobs.
	QueueURL string
	// QueueRoutes maps a source name, or a dotted source prefix, to the queue
	// its jobs belong on. See ParseQueueRoutes.
	QueueRoutes map[string]string
	// UserAgent is sent on every outbound HTTP request.
	UserAgent string
	// DeadlineMargin is how much of the invocation's remaining time is reserved
	// for finishing cleanly.
	DeadlineMargin time.Duration
	// MaxRequeues caps deadline-driven re-enqueues of one job.
	MaxRequeues int
	// HostRates overrides the default politeness per hostname.
	HostRates map[string]fetch.HostRate
	// LogLevel is the minimum level emitted.
	LogLevel slog.Level
}

// LoadConfig reads and validates the worker's configuration.
//
// getenv is injected rather than calling os.Getenv directly so the whole
// validation surface is testable without mutating process state, which would
// make the tests order-dependent and unable to run in parallel.
//
// Every failure names the variable and says what was expected. A Lambda that
// fails to start with "lambda-worker: invalid configuration: ARTIFACT_BUCKET is
// required" is diagnosable from the log line alone; one that panics on a nil
// client three minutes later is not.
func LoadConfig(getenv func(string) string) (Config, error) {
	var cfg Config
	var problems []string

	req := func(name string) string {
		v := strings.TrimSpace(getenv(name))
		if v == "" {
			problems = append(problems, name+" is required")
		}
		return v
	}

	cfg.ArtifactBucket = req(EnvArtifactBucket)
	cfg.StateTable = req(EnvStateTable)
	cfg.QueueURL = req(EnvQueueURL)

	routes, err := ParseQueueRoutes(getenv(EnvQueueRoutes))
	if err != nil {
		problems = append(problems, fmt.Sprintf("%s: %v", EnvQueueRoutes, err))
	}
	cfg.QueueRoutes = routes

	ua, uaErr := resolveUserAgent(getenv)
	if uaErr != nil {
		problems = append(problems, uaErr.Error())
	}
	cfg.UserAgent = ua

	cfg.DeadlineMargin = DefaultDeadlineMargin
	if raw := strings.TrimSpace(getenv(EnvDeadlineMargin)); raw != "" {
		d, parseErr := time.ParseDuration(raw)
		switch {
		case parseErr != nil:
			problems = append(problems, fmt.Sprintf("%s=%q is not a duration (e.g. \"20s\")", EnvDeadlineMargin, raw))
		case d <= 0:
			problems = append(problems, fmt.Sprintf("%s=%q must be positive; a zero margin means being killed mid-write", EnvDeadlineMargin, raw))
		default:
			cfg.DeadlineMargin = d
		}
	}

	cfg.MaxRequeues = DefaultMaxRequeues
	if raw := strings.TrimSpace(getenv(EnvMaxRequeues)); raw != "" {
		n, parseErr := strconv.Atoi(raw)
		switch {
		case parseErr != nil:
			problems = append(problems, fmt.Sprintf("%s=%q is not an integer", EnvMaxRequeues, raw))
		case n < 0:
			problems = append(problems, fmt.Sprintf("%s=%q must not be negative", EnvMaxRequeues, raw))
		default:
			cfg.MaxRequeues = n
		}
	}

	rates, ratesErr := ParseHostRates(getenv(EnvHostRates))
	if ratesErr != nil {
		problems = append(problems, fmt.Sprintf("%s: %v", EnvHostRates, ratesErr))
	}
	cfg.HostRates = rates

	level, levelErr := parseLogLevel(getenv(EnvLogLevel))
	if levelErr != nil {
		problems = append(problems, levelErr.Error())
	}
	cfg.LogLevel = level

	if len(problems) > 0 {
		sort.Strings(problems)
		return Config{}, fmt.Errorf("%w: %s", ErrConfig, strings.Join(problems, "; "))
	}
	return cfg, nil
}

// resolveUserAgent builds the User-Agent, refusing the placeholder.
//
// Politeness is a legal posture here, not a courtesy: several targets block
// automation and SEC EDGAR returns 403 without a declared contact. Shipping
// fetch.DefaultUserAgent — whose address is on the RFC 2606 .invalid TLD — would
// advertise an unreachable contact to every site we touch, so the worker refuses
// to start rather than doing that quietly.
func resolveUserAgent(getenv func(string) string) (string, error) {
	if ua := strings.TrimSpace(getenv(EnvUserAgent)); ua != "" {
		if strings.Contains(ua, ".invalid") {
			return "", fmt.Errorf("%s contains the placeholder .invalid domain; set a monitored address", EnvUserAgent)
		}
		return ua, nil
	}

	email := strings.TrimSpace(getenv(EnvContactEmail))
	if email == "" {
		return "", fmt.Errorf("%s is required (or set %s); every request must carry a reachable contact",
			EnvContactEmail, EnvUserAgent)
	}
	if !strings.Contains(email, "@") || strings.HasSuffix(email, ".invalid") {
		return "", fmt.Errorf("%s=%q is not a usable contact address", EnvContactEmail, email)
	}
	url := strings.TrimSpace(getenv(EnvContactURL))
	if url == "" {
		url = "https://github.com/matt/energy-crawler"
	}
	return fmt.Sprintf("EnergyDataCrawler/1.0 (+%s; contact: %s)", url, email), nil
}

// ParseQueueRoutes parses the QUEUE_ROUTES variable: a comma-separated list of
// source=queue-url pairs.
//
//	ercot=https://sqs…/energy-crawler-ercot,tceq.nsr=https://sqs…/energy-crawler-tceq
//
// It exists because docs/ARCHITECTURE.md puts one queue per rate-limit domain: a
// discover job on the ERCOT queue can fan out into fetch jobs for a different
// host, and those belong on that host's queue with its own reserved concurrency,
// not on the queue that happened to produce them.
//
// A key matches a Job.Source exactly, or as a dotted prefix ("ercot" matches
// "ercot.gis"). An empty string yields a nil map, meaning everything goes to the
// default queue.
func ParseQueueRoutes(raw string) (map[string]string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	routes := map[string]string{}
	for _, pair := range strings.Split(raw, ",") {
		pair = strings.TrimSpace(pair)
		if pair == "" {
			continue
		}
		source, url, ok := strings.Cut(pair, "=")
		source = strings.TrimSpace(source)
		url = strings.TrimSpace(url)
		if !ok || source == "" || url == "" {
			return nil, fmt.Errorf("%q is not a source=queue-url pair", pair)
		}
		if prev, dup := routes[source]; dup && prev != url {
			return nil, fmt.Errorf("source %q is routed to both %q and %q", source, prev, url)
		}
		routes[source] = url
	}
	return routes, nil
}

// ParseHostRates parses the HOST_RATES variable: a comma-separated list of
// host=requests-per-second[:burst] entries.
//
//	www.ercot.com=0.25:1,www.tceq.texas.gov=0.5
//
// Politeness defaults are conservative and live in internal/fetch; this exists
// so a host that turns out to need slowing down further can be throttled by
// changing an environment variable rather than by shipping a build.
func ParseHostRates(raw string) (map[string]fetch.HostRate, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	rates := map[string]fetch.HostRate{}
	for _, entry := range strings.Split(raw, ",") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		host, spec, ok := strings.Cut(entry, "=")
		host = strings.ToLower(strings.TrimSpace(host))
		if !ok || host == "" {
			return nil, fmt.Errorf("%q is not a host=rps[:burst] entry", entry)
		}
		rpsRaw, burstRaw, hasBurst := strings.Cut(strings.TrimSpace(spec), ":")
		rps, err := strconv.ParseFloat(strings.TrimSpace(rpsRaw), 64)
		if err != nil || rps <= 0 {
			return nil, fmt.Errorf("%q: requests-per-second must be a positive number", entry)
		}
		hr := fetch.HostRate{RequestsPerSecond: rps, Burst: 1}
		if hasBurst {
			burst, bErr := strconv.Atoi(strings.TrimSpace(burstRaw))
			if bErr != nil || burst < 1 {
				return nil, fmt.Errorf("%q: burst must be an integer of at least 1", entry)
			}
			hr.Burst = burst
		}
		rates[host] = hr
	}
	return rates, nil
}

// parseLogLevel maps LOG_LEVEL onto a slog level, defaulting to info.
func parseLogLevel(raw string) (slog.Level, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "info":
		return slog.LevelInfo, nil
	case "debug":
		return slog.LevelDebug, nil
	case "warn", "warning":
		return slog.LevelWarn, nil
	case "error":
		return slog.LevelError, nil
	default:
		return slog.LevelInfo, fmt.Errorf("%s=%q is not one of debug, info, warn, error", EnvLogLevel, raw)
	}
}
