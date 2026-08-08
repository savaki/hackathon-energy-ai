# `internal/fetch` — implementation notes

The single polite HTTP client. It implements `core.HTTPClient` and is the only
sanctioned way for a crawler to make a network call. Nothing else in the tree
was touched.

```
internal/fetch/
  client.go     Client, Do, retry loop, redirects, conditional requests
  config.go     Config + every default, the sleep/jitter test seams
  errors.go     typed errors and sentinels
  limiter.go    per-host token buckets (golang.org/x/time/rate)
  robots.go     robots.txt fetch, cache, enforcement, Crawl-delay
  *_test.go     table-driven tests, httptest only, no real network
```

Status: `go build ./...`, `go vet ./...` clean; `go test -race ./internal/fetch/...`
passes at **93.5%** statement coverage.

## What a source implementer needs to know

```go
client := fetch.New(fetch.Config{
        UserAgent: "AcmeEnergyBot/1.0 (+https://acme.example; data@acme.example)",
        State:     stateStore,
        HostRates: map[string]fetch.HostRate{
                "www.ercot.com": {RequestsPerSecond: 0.25, Burst: 1},
        },
})

resp, err := client.Do(ctx, core.Request{
        URL:            "https://www.ercot.com/misapp/GetReports.do?reportTypeId=15933",
        ConditionalKey: "ercot.gis:reports-index", // opt in to 304 + hash caching
})
```

Five things that will bite you if you skip them:

1. **`ConditionalKey` is opt-in.** Leave it empty and every fetch is
   unconditional and nothing is written to `StateStore`. Set it to a stable
   per-artifact string (not the URL, unless the URL is stable) and you get
   `If-None-Match` / `If-Modified-Since` plus content-hash change detection for
   free.
2. **`resp.NotModified` is a success, not an error.** It is set on a real 304
   *and* on a 200 whose SHA-256 matches what we stored last time. In the
   hash-match case the body is still returned, so you can use it or skip it.
   Report it up as `Result.NotModified` — the architecture doc requires no-ops
   to be visible.
3. **Do returns a response *and* an error on 4xx/5xx.** `err` wraps
   `ErrBadStatus` (or `ErrRateLimited` for 429) and `resp` still carries the
   body, so you can log the origin's error page without a second request.
   Checking only `err` is still correct.
4. **robots.txt is enforced.** A disallowed path fails with
   `ErrRobotsDisallowed` and the request never goes out. Overriding it requires
   `Request.AllowRobotsDisallowed = true` at the call site, which is
   deliberately greppable in review.
5. **Do not construct your own `http.Client`.** There is no politeness anywhere
   else.

Classify failures with `errors.Is`, and pull detail with `errors.As`:

| Sentinel | Typed error | Meaning | Sane reaction |
|---|---|---|---|
| `ErrRobotsDisallowed` | `*RobotsDisallowedError` | disallowed by rule, or robots.txt unavailable (fail closed) | do not retry; mark the source |
| `ErrRateLimited` | `*RateLimitedError` | 429 survived the retry budget | back off at the job level |
| `ErrBadStatus` | `*BadStatusError` | non-retryable or exhausted status | inspect `Snippet`, likely a real breakage |
| `ErrTooLarge` | `*TooLargeError` | body over `MaxBodyBytes` | raise the cap deliberately, or stop fetching it |
| `ErrPoliteWaitExceeded` | `*PoliteWaitError` | the host's token bucket owes more delay than the time budget | **re-enqueue the job**, the source is fine |
| `ErrCrossHostRedirect` / `ErrTooManyRedirects` | `*RedirectError` | redirect policy refused | widen `RedirectPolicy` if legitimate |
| `ErrTransport` | `*TransportError` | DNS/TLS/reset survived retries | transient; let the queue redeliver |
| `ErrInvalidRequest` | `*InvalidRequestError` | the request could never work | fix the caller |

`context.Canceled` / `context.DeadlineExceeded` pass through unwrapped.

## Defaults chosen, and why

| Knob | Default | Rationale |
|---|---|---|
| `UserAgent` | `EnergyDataCrawler/0.1 (+…; contact: energy-crawler@example.invalid)` | descriptive + contact; SEC EDGAR 403s without one. **Operators must override the contact address.** The `.invalid` TLD (RFC 2606) makes shipping the placeholder obvious in logs |
| `RobotsAgents` | `EnergyDataCrawler`, `ClaudeBot`, `GPTBot`, `CCBot` | see "AI-crawler tokens" below |
| Rate limit | 0.5 req/s, burst 1, **per hostname** | one request every two seconds against under-provisioned state agency servers. Ports are excluded from the key so http and https share one budget |
| `MaxAttempts` | 4 (1 original + 3 retries) | |
| `MaxElapsed` | 2 min per `Do` | bounds one call including all backoff |
| Backoff | 500 ms base, ×2, cap 30 s, **full jitter** | full jitter decorrelates a Lambda fan-out that all saw the same 503 |
| `MaxRetryAfter` | 2 min | a longer `Retry-After` is refused immediately rather than parked — Lambda pays for wall time |
| `MaxBodyBytes` | 256 MiB | above the largest expected bulk artifact, far below what OOMs a 512 MB Lambda |
| `RobotsTTL` / `RobotsFailureTTL` | 1 hour / 1 minute | a transient 500 must not lock a source out for an hour |
| `MaxCrawlDelay` | 60 s | clamp; a site asking for an hour is asking us not to crawl it |
| `RedirectPolicy` | `RedirectSameHost`, max 10 | |
| `RequestTimeout` | 60 s per attempt | |
| `RetryIdempotentOnly` | `false` | every POST we make is a search form; flip it before pointing this at anything with side effects |
| `CookieJar` | `nil` | opt in for ColdFusion session flows; otherwise no cross-request state |

The zero `Config` is fully usable — `New` fills in everything, and negative
values fall back to defaults rather than producing a broken client.

## Decisions worth arguing with

**robots.txt: fail-open vs fail-closed.**

| Outcome | Decision |
|---|---|
| 2xx, parses | enforce the rules |
| 2xx, unparseable | **allow** — a malformed file is not evidence of intent to exclude |
| any 4xx incl. 401/403 | **allow** — RFC 9309 §2.3.1.3 treats "unavailable" as unrestricted. Note this differs from Google's historical 401/403-means-total-ban reading, and from `robotstxt.FromStatusAndBytes`, which is why status handling is done here rather than delegated |
| 5xx | **deny** (fail closed) |
| transport failure | **deny** (fail closed) |
| oversized robots.txt | allow — it isn't robots.txt |

Failing closed on 5xx is the load-bearing choice: "we could not read the rules"
must never collapse into "there are no rules", and a server too broken to serve
robots.txt is one we should not be hammering. The 1-minute failure TTL keeps
that from turning a blip into an outage. A cancelled context or an exhausted
politeness budget is **not** cached as a denial — that state is ours, not the
origin's.

**AI-crawler tokens are in the default agent set.** `schedule.dcwpower.com`
disallows `ClaudeBot`, `GPTBot` and `CCBot` by name. A site that went to the
trouble of naming AI crawlers has expressed an intent that renaming our UA
would route around. So a disallow for *any* configured token refuses the
request, and `Config.RobotsAgents` is the explicit, reviewable place to opt out.
`Client.CheckRobots(ctx, url)` exposes the same decision without fetching, so
the registry can mark such sources and drop them from default runs.

**Redirects are followed manually** (`CheckRedirect` returns
`ErrUseLastResponse`). Every hop is independently robots-checked and
rate-limited against its own host, and `FinalURL` is exact rather than inferred.
Letting `net/http` follow them would silently escape both the robots decision
and the rate limit computed for the original host.

**Crawl-delay only ever tightens.** It is fed into the host bucket as
`1/delay` req/s with burst forced to 1, and is ignored if your configured rate
is already stricter.

**Oversized bodies are discarded, not truncated.** A partial artifact that
hashes and stores like a valid one is worse than no artifact.

**A `PoliteWaitError` is a scheduling signal, not a failure.** It means the
token bucket owes this request more delay than `MaxElapsed` allows. Re-enqueue;
the source is healthy.

## Gotchas

- **Do not set `Accept-Encoding` yourself.** `net/http` only decompresses
  transparently when it added the header itself. Setting it by hand returns
  gzipped bytes and silently breaks every parser. The client logs a warning if a
  caller does it. (This was a real bug caught in review; there is a regression
  test, including one for a decompression bomb — the size cap applies *after*
  inflation.)
- `Request.Body` and `Request.FormValues` are mutually exclusive.
- A `Host` entry in `Request.Headers` is honoured (net/http ignores it in the
  header map; we move it to `http.Request.Host`).
- Callers cannot blank the User-Agent — an empty override is replaced.
- URLs are passed through `url.URL.Redacted()` before reaching any error
  message, log line or `FinalURL`, so credentials embedded in a source config
  cannot leak into the audit trail.
- `Response.Headers` is `map[string]string`, so multi-valued headers keep only
  the first value (that is the shape `core.Response` dictates). Keys are
  canonical MIME form.
- One `Client` per process. The rate limiters and robots cache live on it, so
  two clients means two politeness budgets.

## Testing approach

No test makes a real network call, and no test sleeps on the wall clock except
one 1 ms case that exists solely to cover the production sleep helper.

`Config` carries two unexported seams, `sleep` and `jitter`, which the in-package
tests replace with a recorder that advances a virtual `core.Clock` instead of
waiting. Rate-limit and backoff assertions are therefore on exact durations —
"the second request to this host was asked to wait 1 s", "backoff was 100 ms then
200 ms" — rather than on elapsed time. Distinct hostnames are routed to one
`httptest.Server` by a transport that rewrites the dial address, which is what
makes per-host behaviour testable without DNS.

Covered: 304 handling and validator refresh, hash-equality `NotModified`,
retry-then-succeed, retry exhaustion (5xx and 429), `Retry-After` as
delta-seconds and as HTTP-date (future, past, unparseable), `Retry-After` beyond
the cap, elapsed-budget exhaustion, no-retry on non-429 4xx, context cancellation
mid-retry and mid-rate-limit-wait, transport-failure retry, robots
allow/deny/missing/unparseable/5xx/transport-failure/redirect/caching/per-origin
keying/stampede, Crawl-delay honoured, clamped, never loosening and disabled,
oversized bodies with and without `Content-Length`, gzip transparency and
decompression bombs, form POST encoding, redirect policies, 303 POST→GET
degradation, cookie jar on and off, credential redaction, and a concurrent
race test across hosts.

## Notes on the contract

No defects found in `internal/core/core.go`; it was not modified. Two
observations for whoever owns it:

- `Response.Headers map[string]string` cannot represent repeated headers
  (`Set-Cookie`, multiple `Link`). Fine for current sources; if a parser ever
  needs them, that field has to become `map[string][]string`.
- `Response` has no field for "which validator did we send" or "how many
  attempts did this take". Both are currently only reachable through the typed
  errors. If run manifests want per-fetch attempt counts, that belongs on
  `Response`.
