package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/savaki/hackathon-energy-ai/lambda/internal/store"
	"github.com/savaki/hackathon-energy-ai/lambda/internal/userid"
	"github.com/savaki/hackathon-energy-ai/lambda/internal/watchstore"
)

type memoryStore struct {
	projects []store.Project
}

func (s memoryStore) List(context.Context) ([]store.Project, error) {
	return s.projects, nil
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
	h, err := New(Options{})
	if err != nil {
		t.Fatalf("build app: %v", err)
	}
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/", nil))
	if rr.Code == http.StatusFound || strings.HasPrefix(rr.Header().Get("Location"), "/login") {
		t.Fatalf("frontend unexpectedly redirected to login: %d %q", rr.Code, rr.Header().Get("Location"))
	}
}

// memoryWatches keeps watches per user id so the test can prove the cookie is
// what separates one caller's list from another's.
type memoryWatches struct {
	watches map[string][]watchstore.Watch
}

func (m *memoryWatches) Add(_ context.Context, w watchstore.Watch) (watchstore.Watch, error) {
	m.watches[w.UserID] = append(m.watches[w.UserID], w)
	return w, nil
}

func (m *memoryWatches) Remove(_ context.Context, userID, projectID string) error {
	m.watches[userID] = slices.DeleteFunc(m.watches[userID], func(w watchstore.Watch) bool {
		return w.ProjectID == projectID
	})
	return nil
}

func (m *memoryWatches) List(_ context.Context, userID string) ([]watchstore.Watch, error) {
	return m.watches[userID], nil
}

func TestWatchListFollowsTheAnonymousUserCookie(t *testing.T) {
	watches := &memoryWatches{watches: map[string][]watchstore.Watch{}}
	h, err := New(Options{Store: memoryStore{}, Watches: watches})
	if err != nil {
		t.Fatalf("build app: %v", err)
	}

	// First call arrives cookieless and is handed an identity.
	rr := graphQL(t, h, nil, `mutation { watchProject(projectId: "prj_1", projectName: "Ranger Creek") { projectId } }`)
	cookies := rr.Result().Cookies()
	if len(cookies) != 1 || cookies[0].Name != userid.CookieName {
		t.Fatalf("cookies = %#v", cookies)
	}
	if ids := len(watches.watches); ids != 1 {
		t.Fatalf("watch owners = %d, want 1", ids)
	}

	// Same cookie sees the watch...
	if got := watchedIDs(t, graphQL(t, h, cookies[0], `{ watches { projectId } }`)); !slices.Equal(got, []string{"prj_1"}) {
		t.Fatalf("watches for the same cookie = %#v", got)
	}
	// ...a different browser does not.
	if got := watchedIDs(t, graphQL(t, h, nil, `{ watches { projectId } }`)); len(got) != 0 {
		t.Fatalf("watches leaked to a new browser: %#v", got)
	}

	// And unwatching clears it.
	graphQL(t, h, cookies[0], `mutation { unwatchProject(projectId: "prj_1") }`)
	if got := watchedIDs(t, graphQL(t, h, cookies[0], `{ watches { projectId } }`)); len(got) != 0 {
		t.Fatalf("watches after unwatch = %#v", got)
	}
}

func graphQL(t *testing.T, h http.Handler, cookie *http.Cookie, query string) *httptest.ResponseRecorder {
	t.Helper()
	body, err := json.Marshal(map[string]string{"query": query})
	if err != nil {
		t.Fatalf("encode query: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, "/graphql", strings.NewReader(string(body)))
	req.Header.Set("Content-Type", "application/json")
	if cookie != nil {
		req.AddCookie(cookie)
	}
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d body = %q", rr.Code, rr.Body.String())
	}
	return rr
}

func watchedIDs(t *testing.T, rr *httptest.ResponseRecorder) []string {
	t.Helper()
	var result struct {
		Data struct {
			Watches []struct {
				ProjectID string `json:"projectId"`
			} `json:"watches"`
		} `json:"data"`
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &result); err != nil {
		t.Fatalf("decode response: %v: %s", err, rr.Body.String())
	}
	if len(result.Errors) > 0 {
		t.Fatalf("graphql errors: %#v", result.Errors)
	}
	ids := make([]string, 0, len(result.Data.Watches))
	for _, w := range result.Data.Watches {
		ids = append(ids, w.ProjectID)
	}
	return ids
}

func newTestApp(t *testing.T, projects []store.Project) http.Handler {
	t.Helper()
	h, err := New(Options{
		Store: memoryStore{projects: projects},
	})
	if err != nil {
		t.Fatalf("build app: %v", err)
	}
	return h
}
