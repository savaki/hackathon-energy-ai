package auth

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestProtectDisabledInjectsStubUser(t *testing.T) {
	s := testService(middlewareConfig())
	s.Disabled = true

	h := s.Protect(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, ok := UserFrom(r.Context())
		if !ok {
			t.Fatal("missing user")
		}
		if user != stubUser {
			t.Fatalf("user = %#v, want %#v", user, stubUser)
		}
		w.WriteHeader(http.StatusNoContent)
	}))

	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/projects", nil))
	if rr.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want %d", rr.Code, http.StatusNoContent)
	}
}

func TestProtectAcceptsValidSession(t *testing.T) {
	now := time.Date(2026, time.August, 8, 12, 0, 0, 0, time.UTC)
	cfg := middlewareConfig()
	s := testService(cfg)
	s.now = func() time.Time { return now }

	h := s.Protect(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, ok := UserFrom(r.Context())
		if !ok || user.Sub != "auth0|123" || user.Email != "user@example.com" {
			t.Fatalf("user = %#v, ok = %v", user, ok)
		}
		w.WriteHeader(http.StatusNoContent)
	}))

	req := httptest.NewRequest(http.MethodGet, "/projects", nil)
	req.AddCookie(&http.Cookie{
		Name: SessionCookie,
		Value: mintSession([]byte(cfg.SessionSecret), Session{
			Sub: "auth0|123", Email: "user@example.com", Exp: now.Add(time.Hour).Unix(),
		}),
	})
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	if rr.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want %d", rr.Code, http.StatusNoContent)
	}
}

func TestProtectRejectsUnauthenticatedRequests(t *testing.T) {
	s := testService(middlewareConfig())
	next := http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Fatal("protected handler should not run")
	})

	t.Run("graphql gets JSON 401", func(t *testing.T) {
		rr := httptest.NewRecorder()
		s.Protect(next).ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/graphql", nil))
		if rr.Code != http.StatusUnauthorized || rr.Body.String() != `{"error":"unauthorized"}` {
			t.Fatalf("response = %d %q", rr.Code, rr.Body.String())
		}
		if got := rr.Header().Get("Content-Type"); got != "application/json" {
			t.Fatalf("content type = %q", got)
		}
	})

	t.Run("page redirects to login", func(t *testing.T) {
		rr := httptest.NewRecorder()
		s.Protect(next).ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/projects?stage=feed", nil))
		if rr.Code != http.StatusFound {
			t.Fatalf("status = %d, want %d", rr.Code, http.StatusFound)
		}
		if got := rr.Header().Get("Location"); got != "/login?return_to=%2Fprojects%3Fstage%3Dfeed" {
			t.Fatalf("location = %q", got)
		}
	})

	t.Run("cors request gets JSON 401", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/projects", nil)
		req.Header.Set("Sec-Fetch-Mode", "cors")
		rr := httptest.NewRecorder()
		s.Protect(next).ServeHTTP(rr, req)
		if rr.Code != http.StatusUnauthorized {
			t.Fatalf("status = %d, want %d", rr.Code, http.StatusUnauthorized)
		}
	})
}

func TestProtectReportsConfigFailure(t *testing.T) {
	s := testService(middlewareConfig())
	s.loadCfg = func(context.Context) (Config, error) {
		return Config{}, errors.New("boom")
	}
	rr := httptest.NewRecorder()
	s.Protect(http.NotFoundHandler()).ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/", nil))
	if rr.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want %d", rr.Code, http.StatusInternalServerError)
	}
}

func middlewareConfig() Config {
	return Config{
		Domain:        "tenant.example.auth0.com",
		ClientID:      "client-id",
		ClientSecret:  "client-secret",
		SessionSecret: "session-secret",
	}
}
