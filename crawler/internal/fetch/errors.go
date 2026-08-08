package fetch

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"
)

// Sentinel errors. Every failure mode of Client.Do is reported as a typed error
// value that wraps one of these, so callers can branch with errors.Is without
// string matching, and recover detail with errors.As.
//
//	resp, err := client.Do(ctx, req)
//	switch {
//	case errors.Is(err, fetch.ErrRobotsDisallowed):
//	        // skip this source, do not retry
//	case errors.Is(err, fetch.ErrTooLarge):
//	        var tooBig *fetch.TooLargeError
//	        errors.As(err, &tooBig)
//	        log.Warn("body over cap", "limit", tooBig.Limit)
//	}
var (
	// ErrRobotsDisallowed reports that robots.txt forbids the requested path
	// for our user-agent, or that robots.txt could not be established and the
	// fetcher failed closed. See RobotsDisallowedError for the distinction.
	ErrRobotsDisallowed = errors.New("fetch: disallowed by robots.txt")

	// ErrRateLimited reports that the origin returned 429 and the retry budget
	// was exhausted. See RateLimitedError.
	ErrRateLimited = errors.New("fetch: rate limited by origin")

	// ErrTooLarge reports that a response body exceeded Config.MaxBodyBytes.
	// See TooLargeError.
	ErrTooLarge = errors.New("fetch: response body too large")

	// ErrBadStatus reports a non-success HTTP status that the client will not
	// (or can no longer) retry. See BadStatusError.
	ErrBadStatus = errors.New("fetch: bad HTTP status")

	// ErrTooManyRedirects reports that a redirect chain exceeded
	// Config.MaxRedirects.
	ErrTooManyRedirects = errors.New("fetch: too many redirects")

	// ErrCrossHostRedirect reports a redirect to a different host under
	// RedirectSameHost, the default policy.
	ErrCrossHostRedirect = errors.New("fetch: cross-host redirect refused")

	// ErrInvalidRequest reports a core.Request that cannot be executed at all
	// (empty or unparseable URL, non-HTTP scheme, both Body and FormValues set).
	ErrInvalidRequest = errors.New("fetch: invalid request")

	// ErrTransport reports a transport-level failure (DNS, connection reset,
	// TLS) that survived the retry budget.
	ErrTransport = errors.New("fetch: transport failure")

	// ErrPoliteWaitExceeded reports that the per-host rate limiter owes this
	// request a delay longer than the remaining Config.MaxElapsed budget. It
	// is a scheduling signal, not a failure of the origin: re-enqueue the job
	// rather than treating the source as broken.
	ErrPoliteWaitExceeded = errors.New("fetch: rate-limit wait exceeds time budget")
)

// PoliteWaitError reports that honouring the per-host rate limit would take
// longer than the caller's time budget. It wraps ErrPoliteWaitExceeded and
// context.DeadlineExceeded.
//
// This is the fetcher refusing to burn Lambda wall-clock time sitting in a
// token-bucket queue. The correct response is almost always to re-enqueue the
// job so another invocation picks it up once the bucket has refilled.
type PoliteWaitError struct {
	// URL is the request that could not be scheduled in time.
	URL string
	// Host is the rate-limit key.
	Host string
	// Wait is how long the token bucket asked us to wait.
	Wait time.Duration
	// Budget is how much of Config.MaxElapsed remained.
	Budget time.Duration
}

// Error implements error.
func (e *PoliteWaitError) Error() string {
	return fmt.Sprintf("fetch: %s: rate limit for %s requires a %s wait, only %s of budget remains",
		e.URL, e.Host, e.Wait, e.Budget)
}

// Is reports PoliteWaitError as ErrPoliteWaitExceeded and as
// context.DeadlineExceeded.
func (e *PoliteWaitError) Is(target error) bool {
	return target == ErrPoliteWaitExceeded || target == context.DeadlineExceeded
}

// RobotsReason explains why a request was refused on robots.txt grounds.
type RobotsReason string

const (
	// ReasonRule means robots.txt was fetched and parsed, and an explicit
	// Disallow rule matched the path for one of the configured agent tokens.
	ReasonRule RobotsReason = "disallow-rule"

	// ReasonUnavailable means robots.txt could not be established — the origin
	// returned 5xx, or the fetch failed at the transport level. The fetcher
	// fails closed in that case: an unknown policy is treated as "deny".
	ReasonUnavailable RobotsReason = "robots-unavailable"
)

// RobotsDisallowedError is returned when a request is refused on robots.txt
// grounds. It wraps ErrRobotsDisallowed.
//
// Set core.Request.AllowRobotsDisallowed to bypass the check for a single
// request. That is deliberately per-call so it is greppable in review.
type RobotsDisallowedError struct {
	// URL is the request URL that was refused.
	URL string
	// Agent is the user-agent token whose group produced the refusal. Empty
	// when Reason is ReasonUnavailable.
	Agent string
	// Reason distinguishes an explicit rule from a fail-closed decision.
	Reason RobotsReason
	// Cause is the underlying error when Reason is ReasonUnavailable.
	Cause error
}

// Error implements error.
func (e *RobotsDisallowedError) Error() string {
	if e.Reason == ReasonUnavailable {
		return fmt.Sprintf("fetch: refusing %s: robots.txt unavailable (failing closed): %v", e.URL, e.Cause)
	}
	return fmt.Sprintf("fetch: refusing %s: robots.txt disallows agent %q", e.URL, e.Agent)
}

// Is reports RobotsDisallowedError as ErrRobotsDisallowed.
func (e *RobotsDisallowedError) Is(target error) bool { return target == ErrRobotsDisallowed }

// Unwrap exposes the underlying transport error when robots.txt was
// unavailable.
func (e *RobotsDisallowedError) Unwrap() error { return e.Cause }

// BadStatusError reports a non-success HTTP status. It wraps ErrBadStatus.
//
// Client.Do returns a non-nil *core.Response alongside this error whenever a
// body was read, so callers can inspect an error page without a second fetch.
type BadStatusError struct {
	// StatusCode is the HTTP status that caused the failure.
	StatusCode int
	// URL is the final URL that produced the status.
	URL string
	// Attempts is how many attempts were made before giving up.
	Attempts int
	// Snippet holds the first bytes of the response body, for diagnostics.
	Snippet string
}

// Error implements error.
func (e *BadStatusError) Error() string {
	msg := fmt.Sprintf("fetch: %s: HTTP %d %s after %d attempt(s)",
		e.URL, e.StatusCode, http.StatusText(e.StatusCode), e.Attempts)
	if e.Snippet != "" {
		msg += ": " + e.Snippet
	}
	return msg
}

// Is reports BadStatusError as ErrBadStatus.
func (e *BadStatusError) Is(target error) bool { return target == ErrBadStatus }

// RateLimitedError reports that the origin returned 429 and the retry budget
// was exhausted. It wraps both ErrRateLimited and ErrBadStatus, since 429 is
// also a bad status; match ErrRateLimited first if you need to distinguish.
type RateLimitedError struct {
	// URL is the request URL that was throttled.
	URL string
	// Attempts is how many attempts were made before giving up.
	Attempts int
	// RetryAfter is the delay the origin last asked for, or zero if it sent no
	// usable Retry-After header.
	RetryAfter time.Duration
	// Snippet holds the first bytes of the response body, for diagnostics.
	Snippet string
}

// Error implements error.
func (e *RateLimitedError) Error() string {
	msg := fmt.Sprintf("fetch: %s: HTTP 429 after %d attempt(s)", e.URL, e.Attempts)
	if e.RetryAfter > 0 {
		msg += fmt.Sprintf(" (Retry-After %s)", e.RetryAfter)
	}
	if e.Snippet != "" {
		msg += ": " + e.Snippet
	}
	return msg
}

// Is reports RateLimitedError as both ErrRateLimited and ErrBadStatus.
func (e *RateLimitedError) Is(target error) bool {
	return target == ErrRateLimited || target == ErrBadStatus
}

// TooLargeError reports that a response body exceeded the configured cap. It
// wraps ErrTooLarge.
//
// The cap exists so a surprise multi-gigabyte artifact cannot exhaust a
// memory-limited Lambda. The body is discarded, not truncated: a partial
// artifact is worse than none, because it would hash and store as if valid.
type TooLargeError struct {
	// URL is the request URL whose body was oversized.
	URL string
	// Limit is the configured Config.MaxBodyBytes.
	Limit int64
	// ContentLength is the origin's declared length, or -1 if unknown, in
	// which case the cap was hit while streaming.
	ContentLength int64
}

// Error implements error.
func (e *TooLargeError) Error() string {
	if e.ContentLength >= 0 {
		return fmt.Sprintf("fetch: %s: body of %d bytes exceeds cap of %d bytes",
			e.URL, e.ContentLength, e.Limit)
	}
	return fmt.Sprintf("fetch: %s: body exceeds cap of %d bytes", e.URL, e.Limit)
}

// Is reports TooLargeError as ErrTooLarge.
func (e *TooLargeError) Is(target error) bool { return target == ErrTooLarge }

// RedirectError reports a redirect that policy refused to follow. It wraps
// ErrCrossHostRedirect or ErrTooManyRedirects depending on Kind.
type RedirectError struct {
	// From is the URL that returned the redirect.
	From string
	// To is the resolved Location target. Empty when the chain was too long.
	To string
	// Hops is how many redirects had been followed when the refusal happened.
	Hops int
	// Kind is the sentinel this error wraps: ErrCrossHostRedirect or
	// ErrTooManyRedirects.
	Kind error
}

// Error implements error.
func (e *RedirectError) Error() string {
	if errors.Is(e.Kind, ErrTooManyRedirects) {
		return fmt.Sprintf("fetch: %s: exceeded %d redirects", e.From, e.Hops)
	}
	return fmt.Sprintf("fetch: %s: refusing cross-host redirect to %s", e.From, e.To)
}

// Is reports RedirectError as its Kind sentinel.
func (e *RedirectError) Is(target error) bool { return target == e.Kind }

// TransportError reports a transport-level failure that survived the retry
// budget. It wraps ErrTransport and the underlying net/http error.
type TransportError struct {
	// URL is the request URL that failed.
	URL string
	// Attempts is how many attempts were made before giving up.
	Attempts int
	// Cause is the underlying net/http error.
	Cause error
}

// Error implements error.
func (e *TransportError) Error() string {
	return fmt.Sprintf("fetch: %s: transport failure after %d attempt(s): %v", e.URL, e.Attempts, e.Cause)
}

// Is reports TransportError as ErrTransport.
func (e *TransportError) Is(target error) bool { return target == ErrTransport }

// Unwrap exposes the underlying net/http error.
func (e *TransportError) Unwrap() error { return e.Cause }

// InvalidRequestError reports a request that cannot be executed at all. It
// wraps ErrInvalidRequest.
type InvalidRequestError struct {
	// URL is the offending request URL, if any.
	URL string
	// Detail explains what is wrong.
	Detail string
}

// Error implements error.
func (e *InvalidRequestError) Error() string {
	if e.URL == "" {
		return "fetch: invalid request: " + e.Detail
	}
	return fmt.Sprintf("fetch: invalid request %q: %s", e.URL, e.Detail)
}

// Is reports InvalidRequestError as ErrInvalidRequest.
func (e *InvalidRequestError) Is(target error) bool { return target == ErrInvalidRequest }
