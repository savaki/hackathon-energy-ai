package userid

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func serve(t *testing.T, req *http.Request) (*httptest.ResponseRecorder, string) {
	t.Helper()
	var seen string
	rr := httptest.NewRecorder()
	Middleware(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		seen = FromContext(r.Context())
	})).ServeHTTP(rr, req)
	return rr, seen
}

func TestMintsAndSetsCookieOnFirstContact(t *testing.T) {
	rr, seen := serve(t, httptest.NewRequest(http.MethodGet, "/", nil))

	cookies := rr.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatalf("cookies = %#v, want 1", cookies)
	}
	c := cookies[0]
	if c.Name != CookieName || c.Value != seen {
		t.Fatalf("cookie %q = %q, context id = %q", c.Name, c.Value, seen)
	}
	if !c.HttpOnly || c.Path != "/" || c.SameSite != http.SameSiteLaxMode || c.MaxAge <= 0 {
		t.Fatalf("cookie attributes = %#v", c)
	}
	if sanitize(seen) == "" {
		t.Fatalf("minted id %q is not in the expected form", seen)
	}
}

func TestReusesExistingCookie(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.AddCookie(&http.Cookie{Name: CookieName, Value: "usr_000102030405060708090a0b0c0d0e0f"})

	rr, seen := serve(t, req)
	if seen != "usr_000102030405060708090a0b0c0d0e0f" {
		t.Fatalf("user id = %q", seen)
	}
	if got := rr.Result().Cookies(); len(got) != 0 {
		t.Fatalf("re-issued cookie: %#v", got)
	}
}

func TestReplacesMalformedCookie(t *testing.T) {
	for _, bad := range []string{"", "nope", "usr_zzzz", "PROJECT#1", "usr_000102030405060708090a0b0c0d0e0f0011"} {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.AddCookie(&http.Cookie{Name: CookieName, Value: bad})
		rr, seen := serve(t, req)
		if seen == bad {
			t.Fatalf("accepted malformed cookie %q", bad)
		}
		if len(rr.Result().Cookies()) != 1 {
			t.Fatalf("no replacement cookie issued for %q", bad)
		}
	}
}

func TestMarksCookieSecureBehindTLSTermination(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("X-Forwarded-Proto", "https")
	rr, _ := serve(t, req)
	if !rr.Result().Cookies()[0].Secure {
		t.Fatal("cookie is not Secure for an https request")
	}

	rr, _ = serve(t, httptest.NewRequest(http.MethodGet, "/", nil))
	if rr.Result().Cookies()[0].Secure {
		t.Fatal("cookie is Secure over plain http; local dev could not keep it")
	}
}

func TestIDsAreUnique(t *testing.T) {
	_, first := serve(t, httptest.NewRequest(http.MethodGet, "/", nil))
	_, second := serve(t, httptest.NewRequest(http.MethodGet, "/", nil))
	if first == second {
		t.Fatalf("two requests minted the same id %q", first)
	}
}
