package auth

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestLoginHandlerBuildsAuth0Redirect(t *testing.T) {
	service := testService(Config{
		Domain:        "tenant.example.auth0.com",
		ClientID:      "client-id",
		ClientSecret:  "client-secret",
		SessionSecret: "session-secret",
	})

	req := httptest.NewRequest(http.MethodGet, "https://app.example.com/login?return_to=%2Fprojects%3Fpage%3D2", nil)
	rec := httptest.NewRecorder()
	service.LoginHandler().ServeHTTP(rec, req)

	if rec.Code != http.StatusFound {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusFound)
	}
	location, err := url.Parse(rec.Header().Get("Location"))
	if err != nil {
		t.Fatalf("parse Location: %v", err)
	}
	if location.Scheme != "https" || location.Host != "tenant.example.auth0.com" || location.Path != "/authorize" {
		t.Fatalf("unexpected redirect location: %s", location)
	}
	query := location.Query()
	for key, want := range map[string]string{
		"response_type": "code",
		"client_id":     "client-id",
		"redirect_uri":  "https://app.example.com/callback",
		"scope":         "openid profile email",
	} {
		if got := query.Get(key); got != want {
			t.Errorf("%s = %q, want %q", key, got, want)
		}
	}

	stateCookie := responseCookie(t, rec.Result(), stateCookie)
	if !stateCookie.HttpOnly || !stateCookie.Secure || stateCookie.SameSite != http.SameSiteLaxMode {
		t.Fatalf("state cookie flags = HttpOnly:%v Secure:%v SameSite:%v", stateCookie.HttpOnly, stateCookie.Secure, stateCookie.SameSite)
	}
	raw, err := base64.RawURLEncoding.DecodeString(stateCookie.Value)
	if err != nil {
		t.Fatalf("decode state cookie: %v", err)
	}
	var state loginState
	if err := json.Unmarshal(raw, &state); err != nil {
		t.Fatalf("parse state cookie: %v", err)
	}
	if state.Nonce == "" || query.Get("state") != state.Nonce {
		t.Fatalf("redirect state %q does not match cookie nonce %q", query.Get("state"), state.Nonce)
	}
	if state.ReturnTo != "/projects?page=2" {
		t.Fatalf("return_to = %q, want %q", state.ReturnTo, "/projects?page=2")
	}
}

func TestCallbackExchangesCodeAndCreatesSession(t *testing.T) {
	var tokenRequestSeen, userInfoRequestSeen bool
	auth0 := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/oauth/token":
			tokenRequestSeen = true
			if r.Method != http.MethodPost {
				t.Errorf("token method = %s, want POST", r.Method)
			}
			if err := r.ParseForm(); err != nil {
				t.Errorf("parse token form: %v", err)
				http.Error(w, "bad form", http.StatusBadRequest)
				return
			}
			for key, want := range map[string]string{
				"grant_type":    "authorization_code",
				"client_id":     "client-id",
				"client_secret": "client-secret",
				"code":          "authorization-code",
				"redirect_uri":  "https://app.example.com/callback",
			} {
				if got := r.Form.Get(key); got != want {
					t.Errorf("token form %s = %q, want %q", key, got, want)
				}
			}
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(`{"access_token":"opaque-access-token","id_token":"unused"}`))
		case "/userinfo":
			userInfoRequestSeen = true
			if got := r.Header.Get("Authorization"); got != "Bearer opaque-access-token" {
				t.Errorf("Authorization = %q", got)
			}
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(`{"sub":"auth0|123","email":"person@example.com"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer auth0.Close()

	now := time.Date(2026, time.August, 8, 12, 0, 0, 0, time.UTC)
	cfg := Config{
		Domain:        strings.TrimPrefix(auth0.URL, "https://"),
		ClientID:      "client-id",
		ClientSecret:  "client-secret",
		SessionSecret: "session-secret",
	}
	service := testService(cfg)
	service.client = auth0.Client()
	service.now = func() time.Time { return now }

	stateJSON, _ := json.Marshal(loginState{Nonce: "expected-state", ReturnTo: "/projects"})
	req := httptest.NewRequest(http.MethodGet, "https://app.example.com/callback?code=authorization-code&state=expected-state", nil)
	req.AddCookie(&http.Cookie{Name: stateCookie, Value: base64.RawURLEncoding.EncodeToString(stateJSON)})
	rec := httptest.NewRecorder()
	service.CallbackHandler().ServeHTTP(rec, req)

	if rec.Code != http.StatusFound || rec.Header().Get("Location") != "/projects" {
		t.Fatalf("callback response = %d Location %q", rec.Code, rec.Header().Get("Location"))
	}
	if !tokenRequestSeen || !userInfoRequestSeen {
		t.Fatalf("Auth0 calls: token=%v userinfo=%v", tokenRequestSeen, userInfoRequestSeen)
	}

	sessionCookie := responseCookie(t, rec.Result(), SessionCookie)
	if !sessionCookie.HttpOnly || !sessionCookie.Secure || sessionCookie.SameSite != http.SameSiteLaxMode {
		t.Fatalf("session cookie flags = HttpOnly:%v Secure:%v SameSite:%v", sessionCookie.HttpOnly, sessionCookie.Secure, sessionCookie.SameSite)
	}
	session, ok := verifySession([]byte(cfg.SessionSecret), sessionCookie.Value, now)
	if !ok {
		t.Fatal("callback minted an invalid session")
	}
	if session.Sub != "auth0|123" || session.Email != "person@example.com" {
		t.Fatalf("unexpected session: %+v", session)
	}
	if session.Exp != now.Add(sessionTTL).Unix() {
		t.Fatalf("session expiry = %d, want %d", session.Exp, now.Add(sessionTTL).Unix())
	}
}

func TestCallbackRejectsMismatchedStateBeforeTokenExchange(t *testing.T) {
	service := testService(Config{
		Domain:        "tenant.example.auth0.com",
		ClientID:      "client-id",
		ClientSecret:  "client-secret",
		SessionSecret: "session-secret",
	})
	stateJSON, _ := json.Marshal(loginState{Nonce: "expected-state", ReturnTo: "/"})
	req := httptest.NewRequest(http.MethodGet, "https://app.example.com/callback?code=code&state=wrong-state", nil)
	req.AddCookie(&http.Cookie{Name: stateCookie, Value: base64.RawURLEncoding.EncodeToString(stateJSON)})
	rec := httptest.NewRecorder()

	service.CallbackHandler().ServeHTTP(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusBadRequest)
	}
}

func TestProtect(t *testing.T) {
	cfg := Config{SessionSecret: "session-secret"}
	service := testService(cfg)
	now := time.Date(2026, time.August, 8, 12, 0, 0, 0, time.UTC)
	service.now = func() time.Time { return now }

	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, ok := UserFrom(r.Context())
		if !ok || user.Sub != "auth0|123" {
			t.Errorf("missing authenticated user: %+v, %v", user, ok)
		}
		w.WriteHeader(http.StatusNoContent)
	})

	t.Run("valid session", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "https://app.example.com/projects", nil)
		req.AddCookie(&http.Cookie{Name: SessionCookie, Value: mintSession([]byte(cfg.SessionSecret), Session{Sub: "auth0|123", Exp: now.Add(time.Hour).Unix()})})
		rec := httptest.NewRecorder()
		service.Protect(next).ServeHTTP(rec, req)
		if rec.Code != http.StatusNoContent {
			t.Fatalf("status = %d, want %d", rec.Code, http.StatusNoContent)
		}
	})

	t.Run("page redirects", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "https://app.example.com/projects?page=2", nil)
		rec := httptest.NewRecorder()
		service.Protect(next).ServeHTTP(rec, req)
		if rec.Code != http.StatusFound || rec.Header().Get("Location") != "/login?return_to=%2Fprojects%3Fpage%3D2" {
			t.Fatalf("response = %d Location %q", rec.Code, rec.Header().Get("Location"))
		}
	})

	t.Run("graphql returns JSON 401", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "https://app.example.com/graphql", strings.NewReader(`{"query":"{ projects { id } }"}`))
		rec := httptest.NewRecorder()
		service.Protect(next).ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized || rec.Header().Get("Content-Type") != "application/json" {
			t.Fatalf("response = %d Content-Type %q", rec.Code, rec.Header().Get("Content-Type"))
		}
	})
}

func testService(cfg Config) *Service {
	return &Service{
		baseURL: "https://app.example.com",
		loadCfg: func(context.Context) (Config, error) { return cfg, nil },
		client:  http.DefaultClient,
		now:     time.Now,
	}
}

func responseCookie(t *testing.T, response *http.Response, name string) *http.Cookie {
	t.Helper()
	for _, cookie := range response.Cookies() {
		if cookie.Name == name {
			return cookie
		}
	}
	t.Fatalf("response does not contain cookie %q", name)
	return nil
}
