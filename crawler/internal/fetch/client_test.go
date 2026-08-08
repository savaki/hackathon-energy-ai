package fetch

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/matt/energy-crawler/internal/core"
)

func TestClient_Do_get_returns_body_status_and_final_url(t *testing.T) {
	t.Parallel()
	var gotUA, gotMethod, gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotUA, gotMethod, gotPath = r.Header.Get("User-Agent"), r.Method, r.URL.Path
		w.Header().Set("Content-Type", "text/plain")
		_, _ = w.Write([]byte("hello"))
	}))
	defer srv.Close()

	c, deps := newTestClient(t, nil)
	resp, err := c.Do(context.Background(), newReq(srv.URL+"/index"))
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Errorf("StatusCode = %d, want 200", resp.StatusCode)
	}
	if string(resp.Body) != "hello" {
		t.Errorf("Body = %q, want %q", resp.Body, "hello")
	}
	if resp.FinalURL != srv.URL+"/index" {
		t.Errorf("FinalURL = %q, want %q", resp.FinalURL, srv.URL+"/index")
	}
	if resp.Headers["Content-Type"] != "text/plain" {
		t.Errorf("Headers[Content-Type] = %q", resp.Headers["Content-Type"])
	}
	if !resp.FetchedAt.Equal(deps.clock.Now()) {
		t.Errorf("FetchedAt = %v, want the injected clock time %v", resp.FetchedAt, deps.clock.Now())
	}
	if gotMethod != http.MethodGet || gotPath != "/index" {
		t.Errorf("server saw %s %s, want GET /index", gotMethod, gotPath)
	}
	if !strings.Contains(gotUA, "TestCrawler/1.0") {
		t.Errorf("User-Agent = %q, want the configured descriptive UA", gotUA)
	}
	if resp.NotModified {
		t.Error("NotModified = true on a plain 200")
	}
}

func TestClient_Do_sends_default_user_agent_when_unconfigured(t *testing.T) {
	t.Parallel()
	var gotUA string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotUA = r.Header.Get("User-Agent")
	}))
	defer srv.Close()

	c, _ := newTestClient(t, func(cfg *Config) { cfg.UserAgent = "" })
	if _, err := c.Do(context.Background(), newReq(srv.URL)); err != nil {
		t.Fatalf("Do: %v", err)
	}
	if gotUA != DefaultUserAgent {
		t.Errorf("User-Agent = %q, want DefaultUserAgent %q", gotUA, DefaultUserAgent)
	}
	if !strings.Contains(gotUA, "contact:") {
		t.Error("default User-Agent must carry a contact address")
	}
	if c.UserAgent() != DefaultUserAgent {
		t.Errorf("UserAgent() = %q", c.UserAgent())
	}
}

func TestClient_Do_form_values_are_posted_urlencoded(t *testing.T) {
	t.Parallel()
	var (
		gotMethod string
		gotCT     string
		gotRaw    string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotCT = r.Header.Get("Content-Type")
		body, _ := io.ReadAll(r.Body)
		gotRaw = string(body)
		_, _ = w.Write([]byte("ok"))
	}))
	defer srv.Close()

	c, _ := newTestClient(t, nil)
	req := newReq(srv.URL + "/coldfusion.cfm")
	req.FormValues = map[string]string{
		"permitNumber": "WQ0001234",
		"county":       "Harris County",
		"submit":       "Search & Go",
	}
	if _, err := c.Do(context.Background(), req); err != nil {
		t.Fatalf("Do: %v", err)
	}

	if gotMethod != http.MethodPost {
		t.Errorf("method = %s, want POST when FormValues is set and Method is empty", gotMethod)
	}
	if gotCT != "application/x-www-form-urlencoded" {
		t.Errorf("Content-Type = %q", gotCT)
	}
	vals, err := url.ParseQuery(gotRaw)
	if err != nil {
		t.Fatalf("body is not urlencoded: %q: %v", gotRaw, err)
	}
	for k, want := range map[string]string{
		"permitNumber": "WQ0001234",
		"county":       "Harris County",
		"submit":       "Search & Go",
	} {
		if got := vals.Get(k); got != want {
			t.Errorf("form[%q] = %q, want %q", k, got, want)
		}
	}
}

func TestClient_Do_invalid_requests_are_rejected(t *testing.T) {
	t.Parallel()
	c, _ := newTestClient(t, nil)

	tests := []struct {
		name string
		req  func() core.Request
		want string
	}{
		{"empty URL", func() core.Request { return newReq("") }, "empty URL"},
		{"non-http scheme", func() core.Request { return newReq("ftp://example.com/f") }, "scheme"},
		{"missing host", func() core.Request { return newReq("http:///path") }, "missing host"},
		{"bad url", func() core.Request { return newReq("http://exa mple.com/\x7f") }, ""},
		{"body and form", func() core.Request {
			r := newReq("http://example.com/x")
			r.Body = []byte("a")
			r.FormValues = map[string]string{"b": "c"}
			return r
		}, "mutually exclusive"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := c.Do(context.Background(), tc.req())
			if !errors.Is(err, ErrInvalidRequest) {
				t.Fatalf("err = %v, want ErrInvalidRequest", err)
			}
			var ire *InvalidRequestError
			if !errors.As(err, &ire) {
				t.Fatalf("errors.As(*InvalidRequestError) failed for %v", err)
			}
			if tc.want != "" && !strings.Contains(ire.Detail, tc.want) {
				t.Errorf("Detail = %q, want it to mention %q", ire.Detail, tc.want)
			}
		})
	}
}

func TestClient_Do_oversized_body_returns_ErrTooLarge(t *testing.T) {
	t.Parallel()
	payload := strings.Repeat("x", 4096)

	tests := []struct {
		name              string
		declareLength     bool
		wantContentLength int64
	}{
		{"content-length declared", true, 4096},
		{"chunked, length unknown", false, -1},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tc.declareLength {
					w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
				} else {
					// Force chunked encoding so ContentLength is -1.
					w.Header().Set("Transfer-Encoding", "chunked")
				}
				_, _ = w.Write([]byte(payload))
			}))
			defer srv.Close()

			c, _ := newTestClient(t, func(cfg *Config) { cfg.MaxBodyBytes = 1024 })
			resp, err := c.Do(context.Background(), newReq(srv.URL))
			if !errors.Is(err, ErrTooLarge) {
				t.Fatalf("err = %v, want ErrTooLarge", err)
			}
			if resp != nil {
				t.Error("no response should be returned when the body is discarded")
			}
			var tl *TooLargeError
			if !errors.As(err, &tl) {
				t.Fatalf("errors.As(*TooLargeError) failed for %v", err)
			}
			if tl.Limit != 1024 {
				t.Errorf("Limit = %d, want 1024", tl.Limit)
			}
			if tl.ContentLength != tc.wantContentLength {
				t.Errorf("ContentLength = %d, want %d", tl.ContentLength, tc.wantContentLength)
			}
		})
	}
}

func TestClient_Do_body_exactly_at_cap_is_accepted(t *testing.T) {
	t.Parallel()
	payload := strings.Repeat("y", 1024)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(payload))
	}))
	defer srv.Close()

	c, _ := newTestClient(t, func(cfg *Config) { cfg.MaxBodyBytes = 1024 })
	resp, err := c.Do(context.Background(), newReq(srv.URL))
	if err != nil {
		t.Fatalf("a body exactly at the cap must be accepted, got %v", err)
	}
	if len(resp.Body) != 1024 {
		t.Errorf("len(Body) = %d, want 1024", len(resp.Body))
	}
}

func TestClient_Do_same_host_redirect_is_followed_and_recorded(t *testing.T) {
	t.Parallel()
	hits := newCounter()
	mux := http.NewServeMux()
	mux.HandleFunc("/start", func(w http.ResponseWriter, r *http.Request) {
		hits.inc("start")
		http.Redirect(w, r, "/middle", http.StatusMovedPermanently)
	})
	mux.HandleFunc("/middle", func(w http.ResponseWriter, r *http.Request) {
		hits.inc("middle")
		http.Redirect(w, r, "/end", http.StatusFound)
	})
	mux.HandleFunc("/end", func(w http.ResponseWriter, r *http.Request) {
		hits.inc("end")
		_, _ = w.Write([]byte("arrived"))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	c, _ := newTestClient(t, nil)
	resp, err := c.Do(context.Background(), newReq(srv.URL+"/start"))
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	if string(resp.Body) != "arrived" {
		t.Errorf("Body = %q", resp.Body)
	}
	if resp.FinalURL != srv.URL+"/end" {
		t.Errorf("FinalURL = %q, want %q", resp.FinalURL, srv.URL+"/end")
	}
	if hits.get("start") != 1 || hits.get("middle") != 1 || hits.get("end") != 1 {
		t.Errorf("each hop should be requested exactly once, got start=%d middle=%d end=%d", hits.get("start"), hits.get("middle"), hits.get("end"))
	}
}

func TestClient_Do_cross_host_redirect_respects_policy(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	mux.HandleFunc("/go", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://elsewhere.example/landed", http.StatusFound)
	})
	mux.HandleFunc("/landed", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("landed on " + r.Host))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	t.Run("same-host policy refuses", func(t *testing.T) {
		c, _ := newTestClient(t, func(cfg *Config) {
			cfg.Transport = hostRouterTransport(srv)
			cfg.RedirectPolicy = RedirectSameHost
		})
		_, err := c.Do(context.Background(), newReq("http://origin.example/go"))
		if !errors.Is(err, ErrCrossHostRedirect) {
			t.Fatalf("err = %v, want ErrCrossHostRedirect", err)
		}
		var re *RedirectError
		if !errors.As(err, &re) {
			t.Fatalf("errors.As(*RedirectError) failed for %v", err)
		}
		if re.To != "http://elsewhere.example/landed" {
			t.Errorf("To = %q", re.To)
		}
	})

	t.Run("any policy follows", func(t *testing.T) {
		c, _ := newTestClient(t, func(cfg *Config) {
			cfg.Transport = hostRouterTransport(srv)
			cfg.RedirectPolicy = RedirectAny
		})
		resp, err := c.Do(context.Background(), newReq("http://origin.example/go"))
		if err != nil {
			t.Fatalf("Do: %v", err)
		}
		if resp.FinalURL != "http://elsewhere.example/landed" {
			t.Errorf("FinalURL = %q", resp.FinalURL)
		}
		if !strings.Contains(string(resp.Body), "elsewhere.example") {
			t.Errorf("Body = %q, want the redirect target's Host", resp.Body)
		}
	})

	t.Run("none policy returns the 3xx unfollowed", func(t *testing.T) {
		c, _ := newTestClient(t, func(cfg *Config) {
			cfg.Transport = hostRouterTransport(srv)
			cfg.RedirectPolicy = RedirectNone
		})
		resp, err := c.Do(context.Background(), newReq("http://origin.example/go"))
		if err != nil {
			t.Fatalf("Do: %v", err)
		}
		if resp.StatusCode != http.StatusFound {
			t.Errorf("StatusCode = %d, want 302", resp.StatusCode)
		}
		if resp.Headers["Location"] != "http://elsewhere.example/landed" {
			t.Errorf("Location = %q", resp.Headers["Location"])
		}
	})
}

func TestClient_Do_redirect_loop_is_capped(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/loop", http.StatusFound)
	}))
	defer srv.Close()

	c, _ := newTestClient(t, func(cfg *Config) { cfg.MaxRedirects = 3 })
	_, err := c.Do(context.Background(), newReq(srv.URL+"/loop"))
	if !errors.Is(err, ErrTooManyRedirects) {
		t.Fatalf("err = %v, want ErrTooManyRedirects", err)
	}
}

func TestClient_Do_303_after_post_becomes_get_without_body(t *testing.T) {
	t.Parallel()
	var secondMethod string
	var secondLength int64
	mux := http.NewServeMux()
	mux.HandleFunc("/submit", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/results", http.StatusSeeOther)
	})
	mux.HandleFunc("/results", func(w http.ResponseWriter, r *http.Request) {
		secondMethod, secondLength = r.Method, r.ContentLength
		_, _ = w.Write([]byte("results"))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	c, _ := newTestClient(t, nil)
	req := newReq(srv.URL + "/submit")
	req.FormValues = map[string]string{"q": "1"}
	resp, err := c.Do(context.Background(), req)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	if secondMethod != http.MethodGet {
		t.Errorf("second hop method = %s, want GET after 303", secondMethod)
	}
	if secondLength > 0 {
		t.Errorf("second hop ContentLength = %d, want no body after 303", secondLength)
	}
	if string(resp.Body) != "results" {
		t.Errorf("Body = %q", resp.Body)
	}
}

func TestClient_Do_caller_headers_override_defaults(t *testing.T) {
	t.Parallel()
	var gotAccept, gotUA string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAccept, gotUA = r.Header.Get("Accept"), r.Header.Get("User-Agent")
	}))
	defer srv.Close()

	c, _ := newTestClient(t, nil)
	req := newReq(srv.URL)
	req.Headers = map[string]string{"accept": "application/json", "User-Agent": "Override/2"}
	if _, err := c.Do(context.Background(), req); err != nil {
		t.Fatalf("Do: %v", err)
	}
	if gotAccept != "application/json" {
		t.Errorf("Accept = %q, want the caller's value with case-insensitive key", gotAccept)
	}
	if gotUA != "Override/2" {
		t.Errorf("User-Agent = %q, want the caller's override", gotUA)
	}
}

func TestRedirectPolicy_String(t *testing.T) {
	t.Parallel()
	for p, want := range map[RedirectPolicy]string{
		RedirectSameHost:  "same-host",
		RedirectAny:       "any",
		RedirectNone:      "none",
		RedirectPolicy(9): "unknown",
	} {
		if got := p.String(); got != want {
			t.Errorf("RedirectPolicy(%d).String() = %q, want %q", p, got, want)
		}
	}
}
