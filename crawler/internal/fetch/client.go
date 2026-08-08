// Package fetch provides the one polite HTTP client every crawler in this
// system uses. It implements core.HTTPClient.
//
// Crawlers must not construct their own http.Client. Politeness is a property
// of the whole crawler, not of each source, and the only way to make it
// unforgettable is to make it the only available path to the network. This
// package therefore owns, in one place:
//
//   - per-host token-bucket rate limiting, with conservative defaults and
//     per-host overrides;
//   - retry with exponential backoff and full jitter on 429 and 5xx, honouring
//     Retry-After in both its delta-seconds and HTTP-date forms;
//   - conditional requests via core.StateStore — If-None-Match /
//     If-Modified-Since, plus a SHA-256 content hash so that origins which
//     send no validators at all (most government sites) still get change
//     detection;
//   - robots.txt fetching, caching and enforcement, failing closed when
//     robots.txt cannot be established;
//   - a descriptive User-Agent with a contact address on every request,
//     including the robots.txt fetch itself;
//   - a hard cap on response body size;
//   - typed errors usable with errors.Is and errors.As.
//
// # Usage
//
//	client := fetch.New(fetch.Config{
//	        UserAgent: "AcmeEnergyBot/1.0 (+https://acme.example; data@acme.example)",
//	        State:     stateStore,
//	        HostRates: map[string]fetch.HostRate{
//	                "www.ercot.com": {RequestsPerSecond: 0.25, Burst: 1},
//	        },
//	})
//
//	resp, err := client.Do(ctx, core.Request{
//	        URL:            "https://www.ercot.com/misapp/GetReports.do?reportTypeId=15933",
//	        ConditionalKey: "ercot.gis:reports-index",
//	})
//	switch {
//	case errors.Is(err, fetch.ErrRobotsDisallowed):
//	        return fmt.Errorf("source is off limits: %w", err)
//	case err != nil:
//	        return err
//	case resp.NotModified:
//	        return nil // a no-op is a success
//	}
//
// # Error and response pairing
//
// Do returns a non-nil *core.Response together with a non-nil error whenever a
// response body was successfully read but the status was unacceptable
// (ErrBadStatus, ErrRateLimited). That lets a caller log the origin's error
// page without a second request. Callers that only check err are still
// correct; they simply discard the extra detail.
package fetch

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/matt/energy-crawler/internal/core"
)

// Client is a polite HTTP client implementing core.HTTPClient. A Client is
// safe for concurrent use by multiple goroutines and is intended to be shared:
// its rate limiters and robots.txt cache are per-Client, so one Client per
// process gives one politeness budget per process.
type Client struct {
	cfg      Config
	http     *http.Client
	limiters *limiterRegistry
	robots   *robotsCache
}

// compile-time assertion that Client satisfies the contract.
var _ core.HTTPClient = (*Client)(nil)

// New returns a Client configured by cfg. The zero Config is valid; every
// unset field takes its documented default. See Config.
func New(cfg Config) *Client {
	cfg = cfg.withDefaults()
	return &Client{
		cfg: cfg,
		http: &http.Client{
			Transport: cfg.Transport,
			Timeout:   cfg.RequestTimeout,
			Jar:       cfg.CookieJar,
			// Redirects are followed manually so that every hop is
			// independently robots-checked and rate-limited, and so FinalURL
			// is exact.
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		limiters: newLimiterRegistry(cfg.DefaultRate, cfg.HostRates),
		robots:   newRobotsCache(),
	}
}

// UserAgent returns the User-Agent this client sends. Exposed so callers can
// log or assert on it.
func (c *Client) UserAgent() string { return c.cfg.UserAgent }

func (c *Client) now() time.Time { return c.cfg.Clock.Now() }

// Do performs req, applying rate limiting, robots.txt enforcement, retries and
// conditional-request handling. It implements core.HTTPClient.
//
// The returned error is always one of the typed errors in this package; use
// errors.Is against the exported sentinels to classify it. Context
// cancellation is reported as ctx.Err() and is never retried.
func (c *Client) Do(ctx context.Context, req core.Request) (*core.Response, error) {
	start := c.now()
	deadline := start.Add(c.cfg.MaxElapsed)

	method, body, headers, err := c.prepare(req)
	if err != nil {
		return nil, err
	}

	target, err := parseTarget(req.URL)
	if err != nil {
		return nil, err
	}

	// Conditional-request validators are attached once and carried across
	// redirects: the validator belongs to the logical artifact, not the hop.
	stored, haveStored := c.loadValidator(ctx, req.ConditionalKey)
	if haveStored {
		if stored.ETag != "" {
			headers["If-None-Match"] = stored.ETag
		}
		if stored.LastModified != "" {
			headers["If-Modified-Since"] = stored.LastModified
		}
	}

	for hop := 0; ; hop++ {
		if hop > c.cfg.MaxRedirects {
			return nil, &RedirectError{From: redact(target), Hops: hop - 1, Kind: ErrTooManyRedirects}
		}
		if !req.AllowRobotsDisallowed {
			if err := c.checkRobots(ctx, target); err != nil {
				return nil, err
			}
		}

		resp, attempts, err := c.attempt(ctx, deadline, method, target, body, headers)
		if err != nil {
			return nil, err
		}

		next, newMethod, ok, err := c.nextHop(resp, target, method, hop)
		if err != nil {
			drainAndClose(resp.Body)
			return nil, err
		}
		if ok {
			drainAndClose(resp.Body)
			if newMethod != method {
				// A 303, or a 301/302 on a POST, degrades to GET without a
				// body — the same rule net/http applies.
				method, body = newMethod, nil
				delete(headers, "Content-Type")
			}
			c.logf("redirect", "from", redact(target), "to", redact(next), "status", resp.StatusCode)
			target = next
			continue
		}

		return c.finish(ctx, req, resp, target, attempts, stored, haveStored)
	}
}

// prepare validates req and derives the wire-level method, body and headers.
func (c *Client) prepare(req core.Request) (method string, body []byte, headers map[string]string, err error) {
	if strings.TrimSpace(req.URL) == "" {
		return "", nil, nil, &InvalidRequestError{Detail: "empty URL"}
	}
	if req.Body != nil && req.FormValues != nil {
		return "", nil, nil, &InvalidRequestError{URL: req.URL, Detail: "Body and FormValues are mutually exclusive"}
	}

	headers = make(map[string]string, len(req.Headers)+2)
	// Sent on every request, including the robots.txt fetch. SEC EDGAR 403s
	// without it.
	//
	// Accept-Encoding is deliberately NOT set here: net/http only decompresses
	// transparently when it added the header itself, so setting it by hand
	// would hand callers gzipped bytes and silently break every parser.
	headers["User-Agent"] = c.cfg.UserAgent

	method = strings.ToUpper(strings.TrimSpace(req.Method))
	body = req.Body

	if req.FormValues != nil {
		// TCEQ's ColdFusion endpoints are POST-only; this is why FormValues
		// exists on the contract at all.
		form := url.Values{}
		for k, v := range req.FormValues {
			form.Set(k, v)
		}
		body = []byte(form.Encode())
		headers["Content-Type"] = "application/x-www-form-urlencoded"
		if method == "" {
			method = http.MethodPost
		}
	}
	if method == "" {
		method = http.MethodGet
	}

	// Caller headers win, so a source can override Accept or Content-Type.
	for k, v := range req.Headers {
		headers[http.CanonicalHeaderKey(k)] = v
	}
	// A caller must not be able to strip the identifying UA, deliberately or
	// by passing an empty value.
	if strings.TrimSpace(headers["User-Agent"]) == "" {
		headers["User-Agent"] = c.cfg.UserAgent
	}
	// Setting Accept-Encoding by hand disables Go's transparent gunzip, so a
	// caller who does it is opting into decoding the body themselves. Warn,
	// because it is nearly always a mistake.
	if _, ok := headers["Accept-Encoding"]; ok {
		c.logf("caller set Accept-Encoding; transparent decompression is disabled for this request", "url", req.URL)
	}
	return method, body, headers, nil
}

// parseTarget parses and validates a request URL.
func parseTarget(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return nil, &InvalidRequestError{URL: raw, Detail: err.Error()}
	}
	switch u.Scheme {
	case "http", "https":
	default:
		return nil, &InvalidRequestError{URL: raw, Detail: "scheme must be http or https, got " + strconv.Quote(u.Scheme)}
	}
	if u.Host == "" {
		return nil, &InvalidRequestError{URL: raw, Detail: "missing host"}
	}
	return u, nil
}

// attempt runs one hop's retry loop and returns the response whose status the
// caller should act on. The response body is unread and still open.
//
// It returns early with an error only for context cancellation, transport
// failures that survived the budget, and rate-limit waits that cannot fit in
// the budget. A retryable status that exhausts the budget is returned as a
// response so that finish can read the body and build a typed error carrying
// the origin's own explanation.
func (c *Client) attempt(ctx context.Context, deadline time.Time, method string, target *url.URL, body []byte, headers map[string]string) (*http.Response, int, error) {
	host := hostKey(target)
	limiter := c.limiters.get(host)

	var lastErr error
	for i := 1; ; i++ {
		if err := ctx.Err(); err != nil {
			return nil, i, err
		}

		now := c.now()
		budget := deadline.Sub(now)
		if budget <= 0 {
			if lastErr != nil {
				return nil, i - 1, &TransportError{URL: redact(target), Attempts: i - 1, Cause: lastErr}
			}
			return nil, i - 1, context.DeadlineExceeded
		}
		if waited, err := limiter.wait(ctx, now, budget, c.cfg.sleep); err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return nil, i, ctxErr
			}
			if errors.Is(err, errWaitExceedsBudget) {
				return nil, i - 1, &PoliteWaitError{
					URL:    redact(target),
					Host:   host,
					Wait:   waited,
					Budget: budget,
				}
			}
			return nil, i, &TransportError{URL: redact(target), Attempts: i - 1, Cause: err}
		}

		httpReq, err := buildRequest(ctx, method, target, body, headers)
		if err != nil {
			return nil, i, err
		}

		resp, err := c.http.Do(httpReq)
		if err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return nil, i, ctxErr
			}
			lastErr = err
			if i >= c.cfg.MaxAttempts || !c.retryableMethod(method) {
				return nil, i, &TransportError{URL: redact(target), Attempts: i, Cause: err}
			}
			delay := c.backoff(i)
			if !c.now().Add(delay).Before(deadline) {
				return nil, i, &TransportError{URL: redact(target), Attempts: i, Cause: err}
			}
			c.logf("retry after transport error", "url", redact(target), "attempt", i, "delay", delay, "err", err)
			if err := c.cfg.sleep(ctx, delay); err != nil {
				return nil, i, err
			}
			continue
		}

		if !retryableStatus(resp.StatusCode) || !c.retryableMethod(method) || i >= c.cfg.MaxAttempts {
			return resp, i, nil
		}

		delay, ok := c.retryDelay(resp, i)
		if !ok || !c.now().Add(delay).Before(deadline) {
			// Either the origin asked us to wait longer than MaxRetryAfter, or
			// the wait does not fit the elapsed budget. Give the caller the
			// response rather than an opaque timeout.
			return resp, i, nil
		}
		drainAndClose(resp.Body)
		c.logf("retry after status", "url", redact(target), "status", resp.StatusCode, "attempt", i, "delay", delay)
		if err := c.cfg.sleep(ctx, delay); err != nil {
			return nil, i, err
		}
	}
}

// buildRequest constructs a fresh *http.Request. A new one is built per attempt
// so the body reader is always rewound.
func buildRequest(ctx context.Context, method string, target *url.URL, body []byte, headers map[string]string) (*http.Request, error) {
	var rdr io.Reader
	if body != nil {
		rdr = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, target.String(), rdr)
	if err != nil {
		return nil, &InvalidRequestError{URL: redact(target), Detail: err.Error()}
	}
	if body != nil {
		req.ContentLength = int64(len(body))
		b := body
		req.GetBody = func() (io.ReadCloser, error) {
			return io.NopCloser(bytes.NewReader(b)), nil
		}
	}
	for k, v := range headers {
		if k == "Host" {
			// net/http ignores a Host entry in Header; it must go on the
			// struct field. Sources that must present a vhost name different
			// from the dialled one rely on this.
			req.Host = v
			continue
		}
		req.Header.Set(k, v)
	}
	return req, nil
}

// nextHop decides whether resp is a redirect that policy allows following.
func (c *Client) nextHop(resp *http.Response, from *url.URL, method string, hop int) (next *url.URL, newMethod string, follow bool, err error) {
	if !isRedirect(resp.StatusCode) || c.cfg.RedirectPolicy == RedirectNone {
		return nil, method, false, nil
	}
	loc := resp.Header.Get("Location")
	if loc == "" {
		return nil, method, false, nil
	}
	ref, perr := url.Parse(loc)
	if perr != nil {
		return nil, method, false, &InvalidRequestError{URL: loc, Detail: "unparseable Location header: " + perr.Error()}
	}
	target := from.ResolveReference(ref)
	if target.Scheme != "http" && target.Scheme != "https" {
		return nil, method, false, &InvalidRequestError{URL: redact(target), Detail: "redirect to non-HTTP scheme"}
	}
	if c.cfg.RedirectPolicy == RedirectSameHost && !strings.EqualFold(target.Hostname(), from.Hostname()) {
		return nil, method, false, &RedirectError{From: redact(from), To: redact(target), Hops: hop, Kind: ErrCrossHostRedirect}
	}

	newMethod = method
	switch resp.StatusCode {
	case http.StatusSeeOther:
		if method != http.MethodHead {
			newMethod = http.MethodGet
		}
	case http.StatusMovedPermanently, http.StatusFound:
		if method == http.MethodPost {
			newMethod = http.MethodGet
		}
	}
	return target, newMethod, true, nil
}

// finish reads the terminal response, applies conditional-request bookkeeping
// and converts an unacceptable status into a typed error.
func (c *Client) finish(ctx context.Context, req core.Request, resp *http.Response, final *url.URL, attempts int, stored core.Validator, haveStored bool) (*core.Response, error) {
	fetchedAt := c.now()
	out := &core.Response{
		StatusCode: resp.StatusCode,
		Headers:    flattenHeaders(resp.Header),
		FinalURL:   redact(final),
		FetchedAt:  fetchedAt,
	}

	if resp.StatusCode == http.StatusNotModified {
		drainAndClose(resp.Body)
		out.NotModified = true
		// Refresh the stored validator so its FetchedAt reflects that we
		// confirmed freshness, and pick up any validator the origin rotated.
		if req.ConditionalKey != "" && c.cfg.State != nil && haveStored {
			v := stored
			if et := resp.Header.Get("ETag"); et != "" {
				v.ETag = et
			}
			if lm := resp.Header.Get("Last-Modified"); lm != "" {
				v.LastModified = lm
			}
			v.FetchedAt = fetchedAt
			c.saveValidator(ctx, req.ConditionalKey, v)
		}
		return out, nil
	}

	body, err := readCapped(resp.Body, c.cfg.MaxBodyBytes, redact(final), resp.ContentLength, attempts)
	if err != nil {
		return nil, err
	}
	out.Body = body

	if resp.StatusCode >= 400 {
		snippet := snippet(body)
		if resp.StatusCode == http.StatusTooManyRequests {
			after, _ := parseRetryAfter(resp.Header.Get("Retry-After"), fetchedAt)
			return out, &RateLimitedError{URL: out.FinalURL, Attempts: attempts, RetryAfter: after, Snippet: snippet}
		}
		return out, &BadStatusError{StatusCode: resp.StatusCode, URL: out.FinalURL, Attempts: attempts, Snippet: snippet}
	}

	if req.ConditionalKey != "" && c.cfg.State != nil && resp.StatusCode == http.StatusOK {
		sum := sha256.Sum256(body)
		hash := hex.EncodeToString(sum[:])
		// Many government sites send neither ETag nor Last-Modified. Hashing
		// the body gives them change detection anyway: identical bytes are
		// reported as NotModified so callers skip re-storing and re-parsing.
		if haveStored && stored.ContentHash != "" && stored.ContentHash == hash {
			out.NotModified = true
		}
		c.saveValidator(ctx, req.ConditionalKey, core.Validator{
			ETag:         resp.Header.Get("ETag"),
			LastModified: resp.Header.Get("Last-Modified"),
			ContentHash:  hash,
			FetchedAt:    fetchedAt,
		})
	}
	return out, nil
}

// loadValidator reads the stored validator for key. A StateStore failure is
// logged and treated as "no validator": a conditional-request optimisation must
// never turn into a fetch failure.
func (c *Client) loadValidator(ctx context.Context, key string) (core.Validator, bool) {
	if key == "" || c.cfg.State == nil {
		return core.Validator{}, false
	}
	v, ok, err := c.cfg.State.GetValidator(ctx, key)
	if err != nil {
		c.logf("validator lookup failed", "key", key, "err", err)
		return core.Validator{}, false
	}
	return v, ok
}

// saveValidator persists a validator, logging rather than failing on error for
// the same reason as loadValidator.
func (c *Client) saveValidator(ctx context.Context, key string, v core.Validator) {
	if err := c.cfg.State.PutValidator(ctx, key, v); err != nil {
		c.logf("validator store failed", "key", key, "err", err)
	}
}

// backoff returns the delay before attempt+1, using exponential growth capped
// at MaxBackoff with full jitter applied.
func (c *Client) backoff(attempt int) time.Duration {
	d := c.cfg.BaseBackoff
	for i := 1; i < attempt; i++ {
		d *= 2
		if d >= c.cfg.MaxBackoff {
			d = c.cfg.MaxBackoff
			break
		}
	}
	if d > c.cfg.MaxBackoff {
		d = c.cfg.MaxBackoff
	}
	return c.cfg.jitter(d)
}

// retryDelay returns how long to wait before retrying resp. It reports false
// when the origin's Retry-After exceeds MaxRetryAfter, meaning "do not retry".
func (c *Client) retryDelay(resp *http.Response, attempt int) (time.Duration, bool) {
	if after, ok := parseRetryAfter(resp.Header.Get("Retry-After"), c.now()); ok {
		if after > c.cfg.MaxRetryAfter {
			return 0, false
		}
		// Retry-After is an instruction, not a suggestion: it is used as-is,
		// without jitter, because the origin named a specific time.
		return after, true
	}
	return c.backoff(attempt), true
}

// parseRetryAfter understands both forms RFC 9110 allows: delta-seconds and an
// HTTP-date. A date in the past yields zero. Unparseable input reports false.
func parseRetryAfter(v string, now time.Time) (time.Duration, bool) {
	v = strings.TrimSpace(v)
	if v == "" {
		return 0, false
	}
	if secs, err := strconv.ParseInt(v, 10, 64); err == nil {
		if secs < 0 {
			return 0, true
		}
		return time.Duration(secs) * time.Second, true
	}
	if t, err := http.ParseTime(v); err == nil {
		d := t.Sub(now)
		if d < 0 {
			d = 0
		}
		return d, true
	}
	return 0, false
}

// retryableStatus reports whether a status is worth trying again. 429 and 5xx
// are; every other 4xx is a statement about the request itself, and repeating
// it is both useless and rude.
func retryableStatus(code int) bool {
	return code == http.StatusTooManyRequests || (code >= 500 && code <= 599)
}

// retryableMethod reports whether this method may be retried under the
// configured policy. See Config.RetryIdempotentOnly.
func (c *Client) retryableMethod(method string) bool {
	if !c.cfg.RetryIdempotentOnly {
		return true
	}
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodOptions, http.MethodTrace:
		return true
	default:
		return false
	}
}

func isRedirect(code int) bool {
	switch code {
	case http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther,
		http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
		return true
	default:
		return false
	}
}

// readCapped reads at most limit bytes, returning TooLargeError if the body is
// bigger. The partial read is discarded rather than returned: a truncated
// artifact that hashes and stores like a valid one is worse than no artifact.
func readCapped(r io.ReadCloser, limit int64, url string, contentLength int64, attempts int) ([]byte, error) {
	defer func() { _ = r.Close() }()
	if contentLength > limit {
		return nil, &TooLargeError{URL: url, Limit: limit, ContentLength: contentLength}
	}
	b, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, &TransportError{URL: url, Attempts: attempts, Cause: err}
	}
	if int64(len(b)) > limit {
		return nil, &TooLargeError{URL: url, Limit: limit, ContentLength: -1}
	}
	return b, nil
}

// drainAndClose releases a connection back to the pool without reading an
// unbounded amount: only enough to make reuse likely.
func drainAndClose(r io.ReadCloser) {
	if r == nil {
		return
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(r, 64<<10))
	_ = r.Close()
}

// flattenHeaders reduces multi-valued headers to their first value, matching
// core.Response's map[string]string shape. Canonical MIME keys are preserved so
// lookups are predictable.
func flattenHeaders(h http.Header) map[string]string {
	if len(h) == 0 {
		return nil
	}
	out := make(map[string]string, len(h))
	for k, v := range h {
		if len(v) > 0 {
			out[k] = v[0]
		}
	}
	return out
}

// snippet returns a short, single-line, printable excerpt of an error body.
func snippet(b []byte) string {
	if len(b) > snippetBytes {
		b = b[:snippetBytes]
	}
	s := strings.TrimSpace(string(b))
	s = strings.Join(strings.Fields(s), " ")
	return strings.ToValidUTF8(s, "")
}

// hostKey is the rate-limit key: hostname without port, lowercased. Ports are
// excluded so http and https to the same server share one budget.
func hostKey(u *url.URL) string { return strings.ToLower(u.Hostname()) }

// redact renders a URL with any embedded password masked. Every URL that
// reaches an error message, a log line or a stored FinalURL goes through it, so
// a credential pasted into a source config cannot leak into the audit trail.
func redact(u *url.URL) string { return u.Redacted() }

// logf emits a structured log line when a Logger was configured.
func (c *Client) logf(msg string, args ...any) {
	if c.cfg.Log != nil {
		c.cfg.Log.Debug(msg, args...)
	}
}
