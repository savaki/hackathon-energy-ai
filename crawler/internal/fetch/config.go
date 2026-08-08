package fetch

import (
	"context"
	"math/rand/v2"
	"net"
	"net/http"
	"time"

	"github.com/matt/energy-crawler/internal/core"
)

// DefaultUserAgent is the User-Agent sent when Config.UserAgent is empty.
//
// It is descriptive and carries a contact address because several targets
// require it: SEC EDGAR returns 403 to requests without a declared UA and
// contact, and operators of state agency sites reasonably expect to be able to
// reach whoever is crawling them.
//
// Operators MUST override this with a real, monitored address before running
// against production sources. The placeholder domain is intentionally
// .invalid (RFC 2606) so that shipping the default is obvious in logs.
const DefaultUserAgent = "EnergyDataCrawler/0.1 (+https://github.com/matt/energy-crawler; contact: energy-crawler@example.invalid)"

// DefaultRobotsAgent is the bare user-agent token matched against robots.txt
// groups when Config.RobotsAgents is empty. robots.txt group matching is a
// prefix match on the lowercased token, not on the full UA string.
const DefaultRobotsAgent = "EnergyDataCrawler"

// Defaults for the politeness and safety knobs. They are deliberately
// conservative: this crawler talks to under-provisioned government web
// servers, where being slow is free and being noticed is expensive.
const (
	// DefaultRequestsPerSecond is one request every two seconds per host.
	DefaultRequestsPerSecond = 0.5
	// DefaultBurst allows no bursting by default — one request at a time.
	DefaultBurst = 1
	// DefaultMaxAttempts is the total number of attempts, not retries: 4
	// attempts means the original plus 3 retries.
	DefaultMaxAttempts = 4
	// DefaultMaxElapsed caps the wall-clock time spent on one Do call
	// including all backoff sleeps.
	DefaultMaxElapsed = 2 * time.Minute
	// DefaultBaseBackoff is the first backoff interval before jitter.
	DefaultBaseBackoff = 500 * time.Millisecond
	// DefaultMaxBackoff caps a single backoff interval before jitter.
	DefaultMaxBackoff = 30 * time.Second
	// DefaultMaxRetryAfter caps how long a Retry-After header can park us. A
	// longer request is refused immediately rather than held open, because a
	// Lambda paying for wall time is a bad place to wait ten minutes.
	DefaultMaxRetryAfter = 2 * time.Minute
	// DefaultMaxBodyBytes is 256 MiB — comfortably above the largest expected
	// bulk artifact (ERCOT GIS workbooks, EIA-860 zips) and comfortably below
	// what would OOM a 512 MB Lambda.
	DefaultMaxBodyBytes int64 = 256 << 20
	// DefaultRobotsMaxBodyBytes caps robots.txt itself at 512 KiB.
	DefaultRobotsMaxBodyBytes int64 = 512 << 10
	// DefaultRobotsTTL is how long a successfully fetched robots.txt is
	// trusted before being re-fetched.
	DefaultRobotsTTL = time.Hour
	// DefaultRobotsFailureTTL is how long a fail-closed robots decision is
	// cached. Short, so a transient 500 does not lock a source out for an hour.
	DefaultRobotsFailureTTL = time.Minute
	// DefaultMaxCrawlDelay caps the Crawl-delay we will honour. A site asking
	// for an hour between requests is asking us not to crawl it; we clamp and
	// let the operator decide rather than silently stalling a worker.
	DefaultMaxCrawlDelay = 60 * time.Second
	// DefaultMaxRedirects is the same limit net/http uses.
	DefaultMaxRedirects = 10
	// DefaultRequestTimeout bounds a single HTTP attempt (not the whole Do).
	DefaultRequestTimeout = 60 * time.Second
	// snippetBytes is how much of an error body is kept in a typed error.
	snippetBytes = 256
)

// RedirectPolicy controls what Client does with 3xx responses.
type RedirectPolicy int

const (
	// RedirectSameHost follows redirects only while the host is unchanged.
	// This is the default: a cross-host redirect escapes the robots.txt
	// decision and the rate limit that were computed for the original host,
	// and government sites redirect to CDNs and login walls often enough that
	// silently following is a real risk. A refusal is reported as
	// ErrCrossHostRedirect.
	RedirectSameHost RedirectPolicy = iota
	// RedirectAny follows redirects to any host. Each hop is still
	// independently robots-checked and rate-limited against its own host.
	RedirectAny
	// RedirectNone returns the 3xx response itself, unfollowed, with no error.
	RedirectNone
)

// String implements fmt.Stringer.
func (p RedirectPolicy) String() string {
	switch p {
	case RedirectSameHost:
		return "same-host"
	case RedirectAny:
		return "any"
	case RedirectNone:
		return "none"
	default:
		return "unknown"
	}
}

// HostRate is a per-host token-bucket setting.
type HostRate struct {
	// RequestsPerSecond is the sustained refill rate. Values <= 0 fall back to
	// DefaultRequestsPerSecond.
	RequestsPerSecond float64
	// Burst is the bucket size. Values <= 0 fall back to DefaultBurst.
	Burst int
}

// Config configures a Client. The zero Config is usable: New fills every field
// with the documented default.
type Config struct {
	// UserAgent is sent on every request, including the robots.txt fetch.
	// Defaults to DefaultUserAgent.
	UserAgent string

	// RobotsAgents are the bare tokens matched against robots.txt user-agent
	// groups. A path is refused if ANY listed token is disallowed.
	//
	// Defaults to DefaultRobotsAgent plus "ClaudeBot", "GPTBot" and "CCBot".
	// That is deliberate: at least one in-scope target
	// (schedule.dcwpower.com) disallows those AI-crawler tokens by name, and
	// a site that has gone to the trouble of naming AI crawlers has expressed
	// an intent that a differently-named UA should not be used to route
	// around. Set this explicitly to opt out of that reading.
	RobotsAgents []string

	// Transport is the underlying round-tripper. Defaults to a clone of
	// http.DefaultTransport with conservative timeouts.
	Transport http.RoundTripper

	// RequestTimeout bounds one HTTP attempt. Defaults to
	// DefaultRequestTimeout. The overall Do call is bounded by ctx and by
	// MaxElapsed.
	RequestTimeout time.Duration

	// DefaultRate applies to any host without a HostRates entry.
	DefaultRate HostRate
	// HostRates overrides DefaultRate per hostname (no port, lowercased).
	HostRates map[string]HostRate

	// RespectCrawlDelay feeds a robots.txt Crawl-delay into the host's token
	// bucket when it is stricter than the configured rate. Defaults to true;
	// set DisableCrawlDelay to turn it off.
	DisableCrawlDelay bool
	// MaxCrawlDelay clamps an honoured Crawl-delay. Defaults to
	// DefaultMaxCrawlDelay.
	MaxCrawlDelay time.Duration

	// MaxAttempts is the total attempt count per HTTP hop, including the
	// first. Defaults to DefaultMaxAttempts. Values < 1 are clamped to 1.
	MaxAttempts int
	// MaxElapsed caps total wall-clock time for one Do, including backoff.
	// Defaults to DefaultMaxElapsed.
	MaxElapsed time.Duration
	// BaseBackoff is the first backoff interval before jitter is applied.
	// Defaults to DefaultBaseBackoff.
	BaseBackoff time.Duration
	// MaxBackoff caps one backoff interval before jitter. Defaults to
	// DefaultMaxBackoff.
	MaxBackoff time.Duration
	// MaxRetryAfter caps an honoured Retry-After. Defaults to
	// DefaultMaxRetryAfter.
	MaxRetryAfter time.Duration

	// MaxBodyBytes caps a response body. Defaults to DefaultMaxBodyBytes.
	MaxBodyBytes int64
	// RobotsMaxBodyBytes caps a robots.txt body. Defaults to
	// DefaultRobotsMaxBodyBytes.
	RobotsMaxBodyBytes int64

	// RobotsTTL is how long a successful robots.txt is cached. Defaults to
	// DefaultRobotsTTL.
	RobotsTTL time.Duration
	// RobotsFailureTTL is how long a fail-closed robots decision is cached.
	// Defaults to DefaultRobotsFailureTTL.
	RobotsFailureTTL time.Duration
	// DisableRobots turns robots.txt enforcement off entirely. It exists for
	// tests and for hitting APIs under a contract that supersedes robots.txt;
	// it is not a default and it is greppable.
	DisableRobots bool

	// RetryIdempotentOnly restricts retries to GET, HEAD, OPTIONS and TRACE.
	//
	// Default false: every method is retried, because every POST this crawler
	// makes is a search form (TCEQ's ColdFusion endpoints), where a duplicate
	// submission is a duplicate query and nothing more. Set it true before
	// pointing this client at anything whose POSTs have side effects.
	RetryIdempotentOnly bool

	// RedirectPolicy controls 3xx handling. Defaults to RedirectSameHost.
	RedirectPolicy RedirectPolicy
	// MaxRedirects caps the redirect chain. Defaults to DefaultMaxRedirects.
	MaxRedirects int

	// CookieJar, when non-nil, is used for the session cookies some legacy
	// endpoints require between a search POST and its results page. Nil means
	// no cookies are stored or sent at all, which is the default: a crawler
	// that accumulates cookies accumulates cross-request state it did not ask
	// for.
	CookieJar http.CookieJar

	// State backs conditional requests. When nil, core.Request.ConditionalKey
	// is ignored and every fetch is unconditional.
	State core.StateStore
	// Clock is used for all timestamps and deadline arithmetic. Defaults to a
	// wall clock.
	Clock core.Clock
	// Log receives politeness and retry events. Optional.
	Log core.Logger

	// sleep and jitter are test seams. Production code uses timer-backed sleep
	// and full jitter; tests substitute deterministic implementations so no
	// test ever waits on wall-clock time.
	sleep  func(ctx context.Context, d time.Duration) error
	jitter func(d time.Duration) time.Duration
}

// withDefaults returns a copy of cfg with every unset field filled in.
func (c Config) withDefaults() Config {
	if c.UserAgent == "" {
		c.UserAgent = DefaultUserAgent
	}
	if len(c.RobotsAgents) == 0 {
		c.RobotsAgents = []string{DefaultRobotsAgent, "ClaudeBot", "GPTBot", "CCBot"}
	}
	if c.Transport == nil {
		c.Transport = defaultTransport()
	}
	if c.RequestTimeout <= 0 {
		c.RequestTimeout = DefaultRequestTimeout
	}
	if c.DefaultRate.RequestsPerSecond <= 0 {
		c.DefaultRate.RequestsPerSecond = DefaultRequestsPerSecond
	}
	if c.DefaultRate.Burst <= 0 {
		c.DefaultRate.Burst = DefaultBurst
	}
	if c.MaxCrawlDelay <= 0 {
		c.MaxCrawlDelay = DefaultMaxCrawlDelay
	}
	if c.MaxAttempts < 1 {
		c.MaxAttempts = DefaultMaxAttempts
	}
	if c.MaxElapsed <= 0 {
		c.MaxElapsed = DefaultMaxElapsed
	}
	if c.BaseBackoff <= 0 {
		c.BaseBackoff = DefaultBaseBackoff
	}
	if c.MaxBackoff <= 0 {
		c.MaxBackoff = DefaultMaxBackoff
	}
	if c.MaxRetryAfter <= 0 {
		c.MaxRetryAfter = DefaultMaxRetryAfter
	}
	if c.MaxBodyBytes <= 0 {
		c.MaxBodyBytes = DefaultMaxBodyBytes
	}
	if c.RobotsMaxBodyBytes <= 0 {
		c.RobotsMaxBodyBytes = DefaultRobotsMaxBodyBytes
	}
	if c.RobotsTTL <= 0 {
		c.RobotsTTL = DefaultRobotsTTL
	}
	if c.RobotsFailureTTL <= 0 {
		c.RobotsFailureTTL = DefaultRobotsFailureTTL
	}
	if c.MaxRedirects <= 0 {
		c.MaxRedirects = DefaultMaxRedirects
	}
	if c.Clock == nil {
		c.Clock = wallClock{}
	}
	if c.sleep == nil {
		c.sleep = sleepCtx
	}
	if c.jitter == nil {
		c.jitter = fullJitter
	}
	// Copy caller-owned maps and slices so later mutation cannot change the
	// behaviour of a running client.
	if c.HostRates != nil {
		hr := make(map[string]HostRate, len(c.HostRates))
		for k, v := range c.HostRates {
			hr[k] = v
		}
		c.HostRates = hr
	}
	c.RobotsAgents = append([]string(nil), c.RobotsAgents...)
	return c
}

// defaultTransport returns a transport tuned for many small requests spread
// across many hosts, with timeouts short enough that a hung government server
// cannot pin a Lambda open until its own deadline.
func defaultTransport() http.RoundTripper {
	return &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		DialContext: (&net.Dialer{
			Timeout:   10 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          100,
		MaxIdleConnsPerHost:   4,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
		ResponseHeaderTimeout: 30 * time.Second,
	}
}

// wallClock is the default core.Clock.
type wallClock struct{}

// Now returns the current time.
func (wallClock) Now() time.Time { return time.Now() }

// Since returns the time elapsed since t.
func (wallClock) Since(t time.Time) time.Duration { return time.Since(t) }

// sleepCtx waits for d or until ctx is done, whichever comes first. It returns
// ctx.Err() if the context ended first, so a cancelled crawl aborts backoff
// promptly instead of finishing its nap.
func sleepCtx(ctx context.Context, d time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if d <= 0 {
		return nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// fullJitter returns a uniformly random duration in [0, d], the "full jitter"
// strategy: it decorrelates retries from a fleet of workers that all saw the
// same origin failure at the same moment, which is exactly what happens when
// Lambda fans out.
func fullJitter(d time.Duration) time.Duration {
	if d <= 0 {
		return 0
	}
	return time.Duration(rand.Int64N(int64(d) + 1))
}
