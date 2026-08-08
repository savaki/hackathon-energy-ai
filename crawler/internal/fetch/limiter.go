package fetch

import (
	"context"
	"errors"
	"sync"
	"time"

	"golang.org/x/time/rate"
)

// limiterRegistry holds one token bucket per host. Hosts are independent by
// construction: waiting on one host's bucket never touches another's lock for
// longer than a map lookup, so a slow host cannot stall a fast one.
type limiterRegistry struct {
	mu       sync.Mutex
	limiters map[string]*hostLimiter

	defaultRate HostRate
	hostRates   map[string]HostRate
}

// hostLimiter is a host's token bucket plus the crawl-delay bookkeeping needed
// to make robots.txt tightening idempotent.
type hostLimiter struct {
	lim *rate.Limiter

	mu sync.Mutex
	// configuredRPS is the rate from Config, before any Crawl-delay.
	configuredRPS float64
	// crawlDelayRPS is the rate implied by robots.txt Crawl-delay, or 0.
	crawlDelayRPS float64
}

func newLimiterRegistry(defaultRate HostRate, hostRates map[string]HostRate) *limiterRegistry {
	return &limiterRegistry{
		limiters:    make(map[string]*hostLimiter),
		defaultRate: defaultRate,
		hostRates:   hostRates,
	}
}

// get returns the limiter for host, creating it on first use.
func (r *limiterRegistry) get(host string) *hostLimiter {
	r.mu.Lock()
	defer r.mu.Unlock()
	if hl, ok := r.limiters[host]; ok {
		return hl
	}
	hr := r.defaultRate
	if override, ok := r.hostRates[host]; ok {
		if override.RequestsPerSecond > 0 {
			hr.RequestsPerSecond = override.RequestsPerSecond
		}
		if override.Burst > 0 {
			hr.Burst = override.Burst
		}
	}
	hl := &hostLimiter{
		lim:           rate.NewLimiter(rate.Limit(hr.RequestsPerSecond), hr.Burst),
		configuredRPS: hr.RequestsPerSecond,
	}
	r.limiters[host] = hl
	return hl
}

// applyCrawlDelay tightens the bucket to at most one request per d, if that is
// stricter than the configured rate. It never loosens: an operator who set a
// slower rate than robots.txt asks for keeps their slower rate.
func (h *hostLimiter) applyCrawlDelay(d time.Duration) {
	if d <= 0 {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	rps := 1 / d.Seconds()
	h.crawlDelayRPS = rps
	if rps >= h.configuredRPS {
		return
	}
	h.lim.SetLimit(rate.Limit(rps))
	// A burst larger than 1 would let us fire several requests back to back
	// despite the delay, which is not what Crawl-delay means.
	h.lim.SetBurst(1)
}

// effectiveRPS reports the rate currently enforced. Used by tests and logging.
func (h *hostLimiter) effectiveRPS() float64 {
	h.mu.Lock()
	defer h.mu.Unlock()
	return float64(h.lim.Limit())
}

// errWaitExceedsBudget is returned by hostLimiter.wait when the required delay
// does not fit the caller's remaining time budget. The client turns it into a
// PoliteWaitError, which carries the numbers.
var errWaitExceedsBudget = errors.New("rate-limit wait exceeds budget")

// wait blocks until the host bucket admits one request, ctx is done, or the
// required delay would exceed maxWait.
//
// It uses Reserve rather than Wait so the sleep goes through the injected
// sleep func, which is what lets tests assert on delays without ever sleeping
// on wall-clock time.
func (h *hostLimiter) wait(ctx context.Context, now time.Time, maxWait time.Duration, sleep func(context.Context, time.Duration) error) (time.Duration, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	res := h.lim.ReserveN(now, 1)
	if !res.OK() {
		// Only possible if burst is 0, which the config layer prevents.
		return 0, errWaitExceedsBudget
	}
	delay := res.DelayFrom(now)
	if delay <= 0 {
		return 0, nil
	}
	if maxWait > 0 && delay > maxWait {
		res.CancelAt(now)
		return delay, errWaitExceedsBudget
	}
	if err := sleep(ctx, delay); err != nil {
		res.CancelAt(now)
		return delay, err
	}
	return delay, nil
}
