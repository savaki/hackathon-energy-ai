package fetch

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/temoto/robotstxt"
)

// robotsMaxRedirects is how many redirects a robots.txt fetch follows. RFC 9309
// section 2.3.1.2 asks crawlers to follow at least five. Cross-host hops are
// allowed here regardless of Config.RedirectPolicy, because http -> https and
// apex -> www redirects on robots.txt are ubiquitous and refusing them would
// make the fetcher fail closed on sites that are perfectly happy to be crawled.
const robotsMaxRedirects = 5

// robotsCache holds one entry per origin (scheme + host + port).
type robotsCache struct {
	mu    sync.Mutex
	hosts map[string]*robotsEntry
}

// robotsEntry is one origin's cached robots.txt decision. Its mutex serialises
// fetches for that origin, so a burst of concurrent requests to a cold host
// produces exactly one robots.txt fetch, and never blocks other hosts.
type robotsEntry struct {
	mu sync.Mutex

	data    *robotstxt.RobotsData
	failure error     // non-nil when the fetch failed and we are failing closed
	expires time.Time // zero means "never fetched"

	crawlDelayApplied bool
}

func newRobotsCache() *robotsCache {
	return &robotsCache{hosts: make(map[string]*robotsEntry)}
}

// entry returns the cache entry for an origin, creating it on first use.
func (rc *robotsCache) entry(origin string) *robotsEntry {
	rc.mu.Lock()
	defer rc.mu.Unlock()
	if e, ok := rc.hosts[origin]; ok {
		return e
	}
	e := &robotsEntry{}
	rc.hosts[origin] = e
	return e
}

// CheckRobots reports whether rawURL may be fetched under the origin's
// robots.txt, without fetching the resource itself.
//
// It returns nil when the path is allowed, an error wrapping
// ErrRobotsDisallowed when it is not, and ErrInvalidRequest for an unusable
// URL. The result is served from the same cache Do uses, so calling it first
// costs nothing extra.
//
// This is what lets the source registry mark a source as off limits and drop
// it from default runs, rather than discovering the refusal one job at a time.
//
//	if err := client.CheckRobots(ctx, "https://schedule.dcwpower.com/outages"); err != nil {
//	        log.Warn("source excluded", "err", err)
//	        return nil
//	}
func (c *Client) CheckRobots(ctx context.Context, rawURL string) error {
	target, err := parseTarget(rawURL)
	if err != nil {
		return err
	}
	return c.checkRobots(ctx, target)
}

// checkRobots enforces robots.txt for target.
//
// Policy, stated explicitly because the choices are load-bearing:
//
//   - 2xx: parse and enforce. A body that fails to parse is treated as absent,
//     i.e. allow — a malformed file is not evidence of an intent to exclude.
//   - 404 or any other 4xx: allow. RFC 9309 section 2.3.1.3 says an
//     "unavailable" status means the crawler may access any resource. This
//     includes 401 and 403, which some crawlers treat as a total ban; we
//     follow the RFC instead.
//   - 5xx, or a transport failure: DENY. Failing closed is the conservative
//     choice: a server that is too broken to serve robots.txt is a server we
//     should not be hammering, and "we could not read the rules" must never
//     mean "there are no rules". This denial is cached only for
//     Config.RobotsFailureTTL (default one minute) so a transient outage does
//     not lock a source out for the full success TTL.
//
// A disallow for ANY configured agent token refuses the request. See
// Config.RobotsAgents for why the AI-crawler tokens are in the default set.
func (c *Client) checkRobots(ctx context.Context, target *url.URL) error {
	if c.cfg.DisableRobots {
		return nil
	}
	origin := originKey(target)
	e := c.robots.entry(origin)

	e.mu.Lock()
	if e.expires.IsZero() || !c.now().Before(e.expires) {
		data, err := c.fetchRobots(ctx, origin)
		// A cancelled caller, or a politeness budget that ran out, says
		// nothing about the origin's policy. Caching either as a denial would
		// lock the host out for RobotsFailureTTL because of something that
		// happened entirely on our side.
		if err != nil && (ctx.Err() != nil || errors.Is(err, ErrPoliteWaitExceeded)) {
			e.mu.Unlock()
			if ctxErr := ctx.Err(); ctxErr != nil {
				return ctxErr
			}
			return err
		}
		e.data, e.failure = data, err
		e.crawlDelayApplied = false
		if err != nil {
			e.expires = c.now().Add(c.cfg.RobotsFailureTTL)
		} else {
			e.expires = c.now().Add(c.cfg.RobotsTTL)
		}
	}
	data, failure := e.data, e.failure
	applyDelay := !e.crawlDelayApplied && failure == nil && data != nil
	if applyDelay {
		e.crawlDelayApplied = true
	}
	e.mu.Unlock()

	if failure != nil {
		return &RobotsDisallowedError{URL: redact(target), Reason: ReasonUnavailable, Cause: failure}
	}
	if data == nil {
		return nil
	}
	if applyDelay && !c.cfg.DisableCrawlDelay {
		c.applyCrawlDelay(target, data)
	}

	path := robotsPath(target)
	for _, agent := range c.cfg.RobotsAgents {
		if !data.FindGroup(agent).Test(path) {
			return &RobotsDisallowedError{URL: redact(target), Agent: agent, Reason: ReasonRule}
		}
	}
	return nil
}

// applyCrawlDelay feeds the strictest Crawl-delay advertised for any of our
// agent tokens into the host's token bucket, clamped to Config.MaxCrawlDelay.
func (c *Client) applyCrawlDelay(target *url.URL, data *robotstxt.RobotsData) {
	var maxDelay time.Duration
	for _, agent := range c.cfg.RobotsAgents {
		if d := data.FindGroup(agent).CrawlDelay; d > maxDelay {
			maxDelay = d
		}
	}
	if maxDelay <= 0 {
		return
	}
	clamped := maxDelay
	if clamped > c.cfg.MaxCrawlDelay {
		clamped = c.cfg.MaxCrawlDelay
		c.logf("clamping robots Crawl-delay", "host", target.Hostname(), "requested", maxDelay, "applied", clamped)
	}
	c.limiters.get(hostKey(target)).applyCrawlDelay(clamped)
	c.logf("applied robots Crawl-delay", "host", target.Hostname(), "delay", clamped)
}

// fetchRobots retrieves and parses origin's robots.txt. A nil RobotsData with a
// nil error means "no rules, allow everything".
func (c *Client) fetchRobots(ctx context.Context, origin string) (*robotstxt.RobotsData, error) {
	target, err := parseTarget(origin + "/robots.txt")
	if err != nil {
		return nil, err
	}
	headers := map[string]string{
		// The robots.txt fetch carries the same identifying UA as everything
		// else, so an operator reading their logs sees one consistent client.
		"User-Agent": c.cfg.UserAgent,
		"Accept":     "text/plain,*/*;q=0.8",
	}
	deadline := c.now().Add(c.cfg.MaxElapsed)

	for hop := 0; ; hop++ {
		if hop > robotsMaxRedirects {
			// Too many redirects on robots.txt: treat as unavailable, which
			// means deny.
			return nil, fmt.Errorf("robots.txt: exceeded %d redirects from %s", robotsMaxRedirects, origin)
		}
		resp, _, err := c.attempt(ctx, deadline, http.MethodGet, target, nil, headers)
		if err != nil {
			return nil, fmt.Errorf("robots.txt fetch: %w", err)
		}

		if isRedirect(resp.StatusCode) {
			loc := resp.Header.Get("Location")
			drainAndClose(resp.Body)
			if loc == "" {
				return nil, fmt.Errorf("robots.txt: %d with no Location from %s", resp.StatusCode, target)
			}
			ref, perr := url.Parse(loc)
			if perr != nil {
				return nil, fmt.Errorf("robots.txt: unparseable Location %q: %w", loc, perr)
			}
			next := target.ResolveReference(ref)
			if next.Scheme != "http" && next.Scheme != "https" {
				return nil, fmt.Errorf("robots.txt: redirect to non-HTTP scheme %q", next.Scheme)
			}
			target = next
			continue
		}

		switch {
		case resp.StatusCode >= 200 && resp.StatusCode < 300:
			body, err := readCapped(resp.Body, c.cfg.RobotsMaxBodyBytes, redact(target), resp.ContentLength, 1)
			if err != nil {
				// An oversized robots.txt is almost certainly not robots.txt.
				// Treat it as absent rather than denying the whole host.
				c.logf("robots.txt unreadable, treating as absent", "url", redact(target), "err", err)
				return nil, nil
			}
			data, perr := robotstxt.FromBytes(body)
			if perr != nil {
				c.logf("robots.txt unparseable, treating as absent", "url", redact(target), "err", perr)
				return nil, nil
			}
			return data, nil

		case resp.StatusCode >= 400 && resp.StatusCode < 500:
			drainAndClose(resp.Body)
			// Missing or forbidden robots.txt means no rules. See doc above.
			return nil, nil

		default:
			snip := ""
			if b, rerr := readCapped(resp.Body, snippetBytes*4, redact(target), resp.ContentLength, 1); rerr == nil {
				snip = snippet(b)
			}
			return nil, fmt.Errorf("robots.txt: HTTP %d from %s: %s", resp.StatusCode, target, snip)
		}
	}
}

// originKey is the robots.txt cache key: scheme://host[:port]. Ports and
// schemes are part of the key because robots.txt is per-origin, unlike the
// rate limiter which is deliberately per-hostname.
func originKey(u *url.URL) string {
	return strings.ToLower(u.Scheme) + "://" + strings.ToLower(u.Host)
}

// robotsPath is the string matched against robots.txt rules: the path plus
// query, which is what the Google/RFC 9309 matching rules operate on.
func robotsPath(u *url.URL) string {
	p := u.EscapedPath()
	if p == "" {
		p = "/"
	}
	if u.RawQuery != "" {
		p += "?" + u.RawQuery
	}
	return p
}
