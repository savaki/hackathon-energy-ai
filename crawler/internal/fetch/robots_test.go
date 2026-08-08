package fetch

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// robotsServer serves a fixed robots.txt and echoes everything else, counting
// hits per path so tests can prove a disallowed path was never requested.
func robotsServer(t *testing.T, status int, body string) (*httptest.Server, *counter) {
	t.Helper()
	hits := newCounter()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.inc(r.URL.Path)
		if r.URL.Path == "/robots.txt" {
			if status != http.StatusOK {
				w.WriteHeader(status)
				_, _ = w.Write([]byte("error page"))
				return
			}
			w.Header().Set("Content-Type", "text/plain")
			_, _ = w.Write([]byte(body))
			return
		}
		_, _ = w.Write([]byte("payload for " + r.URL.Path))
	}))
	t.Cleanup(srv.Close)
	return srv, hits
}

// robotsClient builds a client with robots enforcement ON.
func robotsClient(t *testing.T, srv *httptest.Server, mutate func(*Config)) (*Client, *testDeps) {
	t.Helper()
	return newTestClient(t, func(cfg *Config) {
		cfg.DisableRobots = false
		cfg.Transport = hostRouterTransport(srv)
		if mutate != nil {
			mutate(cfg)
		}
	})
}

func TestClient_Do_robots_allows_permitted_path(t *testing.T) {
	t.Parallel()
	srv, hits := robotsServer(t, http.StatusOK, "User-agent: *\nDisallow: /private/\n")
	c, _ := robotsClient(t, srv, nil)

	resp, err := c.Do(context.Background(), newReq("http://allowed.example/public/report.csv"))
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	if string(resp.Body) != "payload for /public/report.csv" {
		t.Errorf("Body = %q", resp.Body)
	}
	if hits.get("/robots.txt") != 1 {
		t.Errorf("robots.txt fetched %d times, want 1", hits.get("/robots.txt"))
	}
}

func TestClient_Do_robots_disallow_refuses_and_never_requests_the_path(t *testing.T) {
	t.Parallel()
	srv, hits := robotsServer(t, http.StatusOK, "User-agent: *\nDisallow: /private/\n")
	c, _ := robotsClient(t, srv, nil)

	_, err := c.Do(context.Background(), newReq("http://blocked.example/private/secret.xlsx"))
	if !errors.Is(err, ErrRobotsDisallowed) {
		t.Fatalf("err = %v, want ErrRobotsDisallowed", err)
	}
	var rd *RobotsDisallowedError
	if !errors.As(err, &rd) {
		t.Fatalf("errors.As(*RobotsDisallowedError) failed for %v", err)
	}
	if rd.Reason != ReasonRule {
		t.Errorf("Reason = %q, want %q", rd.Reason, ReasonRule)
	}
	if rd.Agent == "" {
		t.Error("Agent should name the token that produced the refusal")
	}
	if hits.get("/private/secret.xlsx") != 0 {
		t.Error("the disallowed path was requested anyway")
	}
}

func TestClient_Do_robots_disallow_is_bypassable_only_explicitly(t *testing.T) {
	t.Parallel()
	srv, hits := robotsServer(t, http.StatusOK, "User-agent: *\nDisallow: /private/\n")
	c, _ := robotsClient(t, srv, nil)

	req := newReq("http://blocked.example/private/secret.xlsx")
	req.AllowRobotsDisallowed = true
	resp, err := c.Do(context.Background(), req)
	if err != nil {
		t.Fatalf("Do with AllowRobotsDisallowed: %v", err)
	}
	if string(resp.Body) != "payload for /private/secret.xlsx" {
		t.Errorf("Body = %q", resp.Body)
	}
	if hits.get("/robots.txt") != 0 {
		t.Error("robots.txt should not even be fetched when the check is bypassed")
	}
}

func TestClient_Do_robots_named_ai_agent_is_refused(t *testing.T) {
	t.Parallel()
	// The schedule.dcwpower.com shape: our own token is not mentioned, but
	// AI-crawler tokens are disallowed by name. The default agent set treats
	// that as a refusal rather than routing around it with a different UA.
	robots := strings.Join([]string{
		"User-agent: *",
		"Allow: /",
		"",
		"User-agent: ClaudeBot",
		"Disallow: /",
		"",
		"User-agent: GPTBot",
		"Disallow: /",
		"",
		"User-agent: CCBot",
		"Disallow: /",
	}, "\n")
	srv, hits := robotsServer(t, http.StatusOK, robots)

	t.Run("default agent set refuses", func(t *testing.T) {
		c, _ := robotsClient(t, srv, func(cfg *Config) { cfg.RobotsAgents = nil })
		_, err := c.Do(context.Background(), newReq("http://schedule.dcwpower.example/outages"))
		if !errors.Is(err, ErrRobotsDisallowed) {
			t.Fatalf("err = %v, want ErrRobotsDisallowed", err)
		}
		var rd *RobotsDisallowedError
		_ = errors.As(err, &rd)
		if rd.Agent != "ClaudeBot" && rd.Agent != "GPTBot" && rd.Agent != "CCBot" {
			t.Errorf("Agent = %q, want one of the named AI tokens", rd.Agent)
		}
		if hits.get("/outages") != 0 {
			t.Error("the disallowed path was requested anyway")
		}
	})

	t.Run("narrowed agent set opts out", func(t *testing.T) {
		c, _ := robotsClient(t, srv, func(cfg *Config) {
			cfg.RobotsAgents = []string{"EnergyDataCrawler"}
		})
		if _, err := c.Do(context.Background(), newReq("http://schedule2.dcwpower.example/outages")); err != nil {
			t.Fatalf("with a narrowed agent set the wildcard Allow applies, got %v", err)
		}
	})
}

func TestClient_Do_robots_missing_means_allow(t *testing.T) {
	t.Parallel()
	for _, status := range []int{
		http.StatusNotFound, http.StatusGone, http.StatusUnauthorized, http.StatusForbidden,
	} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			srv, _ := robotsServer(t, status, "")
			c, _ := robotsClient(t, srv, nil)
			resp, err := c.Do(context.Background(), newReq("http://nofile.example/anything"))
			if err != nil {
				t.Fatalf("a %d on robots.txt means no rules, so the fetch must proceed: %v", status, err)
			}
			if resp.StatusCode != http.StatusOK {
				t.Errorf("StatusCode = %d", resp.StatusCode)
			}
		})
	}
}

func TestClient_Do_robots_unparseable_means_allow(t *testing.T) {
	t.Parallel()
	srv, _ := robotsServer(t, http.StatusOK, "\x00\x01 this is not robots syntax <<<>>>\nDisallow\n")
	c, _ := robotsClient(t, srv, nil)
	if _, err := c.Do(context.Background(), newReq("http://garbage.example/data")); err != nil {
		t.Fatalf("an unparseable robots.txt is not evidence of intent to exclude: %v", err)
	}
}

func TestClient_Do_robots_5xx_fails_closed(t *testing.T) {
	t.Parallel()
	srv, hits := robotsServer(t, http.StatusInternalServerError, "")
	c, _ := robotsClient(t, srv, func(cfg *Config) {
		cfg.MaxAttempts = 1 // do not spend the retry budget on a broken robots.txt
	})

	_, err := c.Do(context.Background(), newReq("http://broken.example/data"))
	if !errors.Is(err, ErrRobotsDisallowed) {
		t.Fatalf("err = %v, want ErrRobotsDisallowed (fail closed)", err)
	}
	var rd *RobotsDisallowedError
	if !errors.As(err, &rd) {
		t.Fatalf("errors.As(*RobotsDisallowedError) failed for %v", err)
	}
	if rd.Reason != ReasonUnavailable {
		t.Errorf("Reason = %q, want %q", rd.Reason, ReasonUnavailable)
	}
	if rd.Unwrap() == nil {
		t.Error("the underlying cause should be preserved")
	}
	if hits.get("/data") != 0 {
		t.Error("the target path was requested despite an unknown robots policy")
	}
}

func TestClient_Do_robots_transport_failure_fails_closed(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	addr := srv.URL
	srv.Close()

	c, _ := newTestClient(t, func(cfg *Config) {
		cfg.DisableRobots = false
		cfg.MaxAttempts = 1
	})
	_, err := c.Do(context.Background(), newReq(addr+"/data"))
	if !errors.Is(err, ErrRobotsDisallowed) {
		t.Fatalf("err = %v, want ErrRobotsDisallowed when robots.txt cannot be reached", err)
	}
}

func TestClient_Do_robots_failure_uses_short_ttl(t *testing.T) {
	t.Parallel()
	srv, hits := robotsServer(t, http.StatusInternalServerError, "")
	c, deps := robotsClient(t, srv, func(cfg *Config) {
		cfg.MaxAttempts = 1
		cfg.RobotsFailureTTL = 30 * time.Second
		cfg.RobotsTTL = time.Hour
	})

	if _, err := c.Do(context.Background(), newReq("http://flaky.example/a")); !errors.Is(err, ErrRobotsDisallowed) {
		t.Fatalf("err = %v", err)
	}
	// Within the failure TTL the denial is cached: no second robots fetch.
	if _, err := c.Do(context.Background(), newReq("http://flaky.example/b")); !errors.Is(err, ErrRobotsDisallowed) {
		t.Fatalf("err = %v", err)
	}
	if got := hits.get("/robots.txt"); got != 1 {
		t.Errorf("robots.txt fetched %d times inside the failure TTL, want 1", got)
	}

	// After the failure TTL it is retried.
	deps.clock.advance(31 * time.Second)
	if _, err := c.Do(context.Background(), newReq("http://flaky.example/c")); !errors.Is(err, ErrRobotsDisallowed) {
		t.Fatalf("err = %v", err)
	}
	if got := hits.get("/robots.txt"); got != 2 {
		t.Errorf("robots.txt fetched %d times after the failure TTL expired, want 2", got)
	}
}

func TestClient_Do_robots_is_cached_per_origin_until_ttl(t *testing.T) {
	t.Parallel()
	srv, hits := robotsServer(t, http.StatusOK, "User-agent: *\nDisallow: /nope/\n")
	c, deps := robotsClient(t, srv, func(cfg *Config) { cfg.RobotsTTL = 10 * time.Minute })

	for i := 0; i < 5; i++ {
		if _, err := c.Do(context.Background(), newReq("http://cached.example/ok")); err != nil {
			t.Fatalf("Do: %v", err)
		}
	}
	if got := hits.get("/robots.txt"); got != 1 {
		t.Errorf("robots.txt fetched %d times for 5 requests, want 1", got)
	}

	deps.clock.advance(11 * time.Minute)
	if _, err := c.Do(context.Background(), newReq("http://cached.example/ok")); err != nil {
		t.Fatalf("Do: %v", err)
	}
	if got := hits.get("/robots.txt"); got != 2 {
		t.Errorf("robots.txt fetched %d times after TTL expiry, want 2", got)
	}
}

func TestClient_Do_robots_cache_is_keyed_per_origin(t *testing.T) {
	t.Parallel()
	hits := newCounter()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/robots.txt" {
			hits.inc(r.Host)
			if strings.HasPrefix(r.Host, "strict.") {
				_, _ = w.Write([]byte("User-agent: *\nDisallow: /\n"))
				return
			}
			_, _ = w.Write([]byte("User-agent: *\nAllow: /\n"))
			return
		}
		_, _ = w.Write([]byte("ok"))
	}))
	defer srv.Close()

	c, _ := robotsClient(t, srv, nil)
	if _, err := c.Do(context.Background(), newReq("http://open.example/x")); err != nil {
		t.Fatalf("open host should be allowed: %v", err)
	}
	if _, err := c.Do(context.Background(), newReq("http://strict.example/x")); !errors.Is(err, ErrRobotsDisallowed) {
		t.Fatalf("strict host should be refused, got %v", err)
	}
	if hits.get("open.example") != 1 || hits.get("strict.example") != 1 {
		t.Errorf("expected one robots.txt fetch per origin, got open=%d strict=%d",
			hits.get("open.example"), hits.get("strict.example"))
	}
}

func TestClient_Do_robots_fetch_is_not_stampeded_by_concurrent_requests(t *testing.T) {
	t.Parallel()
	srv, hits := robotsServer(t, http.StatusOK, "User-agent: *\nAllow: /\n")
	c, _ := robotsClient(t, srv, nil)

	var wg sync.WaitGroup
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := c.Do(context.Background(), newReq("http://busy.example/x")); err != nil {
				t.Errorf("Do: %v", err)
			}
		}()
	}
	wg.Wait()
	if got := hits.get("/robots.txt"); got != 1 {
		t.Errorf("robots.txt fetched %d times under concurrency, want 1", got)
	}
}

func TestClient_Do_robots_sends_the_user_agent(t *testing.T) {
	t.Parallel()
	var robotsUA string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/robots.txt" {
			robotsUA = r.Header.Get("User-Agent")
		}
		_, _ = w.Write([]byte("ok"))
	}))
	defer srv.Close()

	c, _ := robotsClient(t, srv, nil)
	if _, err := c.Do(context.Background(), newReq("http://ua.example/x")); err != nil {
		t.Fatalf("Do: %v", err)
	}
	if !strings.Contains(robotsUA, "TestCrawler/1.0") {
		t.Errorf("robots.txt fetched with User-Agent %q, want the configured UA", robotsUA)
	}
}

func TestClient_Do_robots_redirect_is_followed(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/robots.txt" && r.Host == "apex.example":
			http.Redirect(w, r, "http://www.apex.example/robots.txt", http.StatusMovedPermanently)
		case r.URL.Path == "/robots.txt":
			_, _ = w.Write([]byte("User-agent: *\nDisallow: /admin/\n"))
		default:
			_, _ = w.Write([]byte("ok"))
		}
	}))
	defer srv.Close()

	c, _ := robotsClient(t, srv, nil)
	if _, err := c.Do(context.Background(), newReq("http://apex.example/public")); err != nil {
		t.Fatalf("robots.txt redirects must be followed: %v", err)
	}
	if _, err := c.Do(context.Background(), newReq("http://apex.example/admin/x")); !errors.Is(err, ErrRobotsDisallowed) {
		t.Fatalf("rules from the redirect target must be enforced, got %v", err)
	}
}

func TestClient_Do_robots_crawl_delay_tightens_the_rate_limiter(t *testing.T) {
	t.Parallel()
	srv, _ := robotsServer(t, http.StatusOK, "User-agent: *\nCrawl-delay: 4\nDisallow: /nope/\n")

	t.Run("honoured", func(t *testing.T) {
		c, _ := robotsClient(t, srv, func(cfg *Config) {
			cfg.DefaultRate = HostRate{RequestsPerSecond: 100, Burst: 100}
		})
		if _, err := c.Do(context.Background(), newReq("http://slow.example/x")); err != nil {
			t.Fatalf("Do: %v", err)
		}
		got := c.limiters.get("slow.example").effectiveRPS()
		if want := 0.25; got != want {
			t.Errorf("effective rate = %v rps, want %v (one request per 4s Crawl-delay)", got, want)
		}
	})

	t.Run("clamped to MaxCrawlDelay", func(t *testing.T) {
		srv2, _ := robotsServer(t, http.StatusOK, "User-agent: *\nCrawl-delay: 3600\n")
		c, _ := robotsClient(t, srv2, func(cfg *Config) {
			cfg.DefaultRate = HostRate{RequestsPerSecond: 100, Burst: 100}
			cfg.MaxCrawlDelay = 10 * time.Second
		})
		if _, err := c.Do(context.Background(), newReq("http://glacial.example/x")); err != nil {
			t.Fatalf("Do: %v", err)
		}
		got := c.limiters.get("glacial.example").effectiveRPS()
		if want := 0.1; got != want {
			t.Errorf("effective rate = %v rps, want %v (clamped to 10s)", got, want)
		}
	})

	t.Run("never loosens a stricter configured rate", func(t *testing.T) {
		c, _ := robotsClient(t, srv, func(cfg *Config) {
			cfg.DefaultRate = HostRate{RequestsPerSecond: 0.05, Burst: 1} // one per 20s
		})
		if _, err := c.Do(context.Background(), newReq("http://strictcfg.example/x")); err != nil {
			t.Fatalf("Do: %v", err)
		}
		got := c.limiters.get("strictcfg.example").effectiveRPS()
		if want := 0.05; got != want {
			t.Errorf("effective rate = %v rps, want the stricter configured %v", got, want)
		}
	})

	t.Run("disabled", func(t *testing.T) {
		c, _ := robotsClient(t, srv, func(cfg *Config) {
			cfg.DefaultRate = HostRate{RequestsPerSecond: 100, Burst: 100}
			cfg.DisableCrawlDelay = true
		})
		if _, err := c.Do(context.Background(), newReq("http://ignoredelay.example/x")); err != nil {
			t.Fatalf("Do: %v", err)
		}
		got := c.limiters.get("ignoredelay.example").effectiveRPS()
		if want := 100.0; got != want {
			t.Errorf("effective rate = %v rps, want the configured %v", got, want)
		}
	})
}

func TestClient_Do_DisableRobots_skips_the_fetch(t *testing.T) {
	t.Parallel()
	srv, hits := robotsServer(t, http.StatusOK, "User-agent: *\nDisallow: /\n")
	c, _ := newTestClient(t, func(cfg *Config) {
		cfg.DisableRobots = true
		cfg.Transport = hostRouterTransport(srv)
	})
	if _, err := c.Do(context.Background(), newReq("http://ignored.example/anything")); err != nil {
		t.Fatalf("Do: %v", err)
	}
	if hits.get("/robots.txt") != 0 {
		t.Error("robots.txt was fetched despite DisableRobots")
	}
}

func TestRobotsPath(t *testing.T) {
	t.Parallel()
	tests := []struct{ in, want string }{
		{"http://h.example", "/"},
		{"http://h.example/", "/"},
		{"http://h.example/a/b.csv", "/a/b.csv"},
		{"http://h.example/a?b=c&d=e", "/a?b=c&d=e"},
		{"http://h.example/a%20b", "/a%20b"},
	}
	for _, tc := range tests {
		u, err := parseTarget(tc.in)
		if err != nil {
			t.Fatalf("parseTarget(%q): %v", tc.in, err)
		}
		if got := robotsPath(u); got != tc.want {
			t.Errorf("robotsPath(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestOriginKey(t *testing.T) {
	t.Parallel()
	tests := []struct{ in, want string }{
		{"http://Example.COM/a", "http://example.com"},
		{"https://example.com:8443/a", "https://example.com:8443"},
		{"https://example.com/a", "https://example.com"},
	}
	for _, tc := range tests {
		u, err := parseTarget(tc.in)
		if err != nil {
			t.Fatalf("parseTarget(%q): %v", tc.in, err)
		}
		if got := originKey(u); got != tc.want {
			t.Errorf("originKey(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}
