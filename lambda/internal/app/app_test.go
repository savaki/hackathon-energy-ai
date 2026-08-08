package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/savaki/hackathon-energy-ai/lambda/internal/auth"
	"github.com/savaki/hackathon-energy-ai/lambda/internal/store"
)

type memoryStore struct {
	projects []store.Project
}

func (s memoryStore) List(context.Context) ([]store.Project, error) {
	return s.projects, nil
}

func TestNewRequiresAuthService(t *testing.T) {
	if _, err := New(Options{}); err == nil {
		t.Fatal("expected missing auth service error")
	}
}

func TestHealthIsPublic(t *testing.T) {
	h := newTestApp(t, nil)
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/health", nil))

	if rr.Code != http.StatusOK || rr.Body.String() != `{"status":"ok"}` {
		t.Fatalf("response = %d %q", rr.Code, rr.Body.String())
	}
	if got := rr.Header().Get("Content-Type"); got != "application/json" {
		t.Fatalf("content type = %q", got)
	}
}

func TestHealthRejectsOtherMethods(t *testing.T) {
	h := newTestApp(t, nil)
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/health", nil))
	if rr.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want %d", rr.Code, http.StatusMethodNotAllowed)
	}
}

func TestGraphQLRouteUsesSharedSchema(t *testing.T) {
	h := newTestApp(t, []store.Project{{ID: "prj_1", Name: "Ranger Creek", Company: "Ranger", Stage: "feed"}})
	body := `{"query":"{ projects { id name stage } }"}`
	req := httptest.NewRequest(http.MethodPost, "/graphql", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d body = %q", rr.Code, rr.Body.String())
	}
	var result struct {
		Data struct {
			Projects []struct {
				ID    string `json:"id"`
				Name  string `json:"name"`
				Stage string `json:"stage"`
			} `json:"projects"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &result); err != nil {
		t.Fatalf("decode response: %v: %s", err, rr.Body.String())
	}
	if len(result.Data.Projects) != 1 || result.Data.Projects[0].ID != "prj_1" || result.Data.Projects[0].Stage != "FEED" {
		t.Fatalf("projects = %#v", result.Data.Projects)
	}
}

func TestFrontendDoesNotRequireAuthentication(t *testing.T) {
	h, err := New(Options{Auth: &auth.Service{}})
	if err != nil {
		t.Fatalf("build app: %v", err)
	}
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/", nil))
	if rr.Code == http.StatusFound || strings.HasPrefix(rr.Header().Get("Location"), "/login") {
		t.Fatalf("frontend unexpectedly redirected to login: %d %q", rr.Code, rr.Header().Get("Location"))
	}
}

func newTestApp(t *testing.T, projects []store.Project) http.Handler {
	t.Helper()
	h, err := New(Options{
		Store: memoryStore{projects: projects},
		Auth:  &auth.Service{Disabled: true},
	})
	if err != nil {
		t.Fatalf("build app: %v", err)
	}
	return h
}
