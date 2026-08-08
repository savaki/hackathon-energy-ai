package gql

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/graphql-go/graphql"

	"github.com/savaki/hackathon-energy-ai/lambda/internal/store"
	"github.com/savaki/hackathon-energy-ai/lambda/internal/userid"
	"github.com/savaki/hackathon-energy-ai/lambda/internal/watchstore"
)

type fakeStore struct {
	projects []store.Project
	err      error
	calls    int
}

func (s *fakeStore) List(context.Context) ([]store.Project, error) {
	s.calls++
	return s.projects, s.err
}

func execute(t *testing.T, st Store, query string, variables map[string]any) *graphql.Result {
	t.Helper()
	return executeWith(t, Options{Store: st}, context.Background(), query, variables)
}

func executeWith(t *testing.T, o Options, ctx context.Context, query string, variables map[string]any) *graphql.Result {
	t.Helper()
	schema, err := NewSchema(o)
	if err != nil {
		t.Fatalf("build schema: %v", err)
	}
	return graphql.Do(graphql.Params{
		Schema:         schema,
		RequestString:  query,
		VariableValues: variables,
		Context:        ctx,
	})
}

func requireNoErrors(t *testing.T, result *graphql.Result) map[string]any {
	t.Helper()
	if len(result.Errors) > 0 {
		t.Fatalf("query errors: %v", result.Errors)
	}
	return result.Data.(map[string]any)
}

func TestSchemaHealth(t *testing.T) {
	data := requireNoErrors(t, execute(t, nil, `{ health }`, nil))
	if data["health"] != "ok" {
		t.Fatalf("health = %v, want ok", data["health"])
	}
}

func TestProjectsReturnsFieldsAndFormatsUpdatedAt(t *testing.T) {
	updatedAt := time.Date(2026, time.August, 8, 12, 30, 45, 0, time.FixedZone("CDT", -5*60*60))
	st := &fakeStore{projects: []store.Project{{
		ID:         "prj_1",
		Name:       "Ranger Creek",
		Company:    "Ranger Creek Power Partners",
		Stage:      "feed",
		Confidence: 0.85,
		Sources:    []string{"ercot", "puct"},
		UpdatedAt:  updatedAt,
	}}}

	data := requireNoErrors(t, execute(t, st, `{
		projects { id name company stage confidence sources updatedAt }
	}`, nil))
	projects := data["projects"].([]any)
	if len(projects) != 1 {
		t.Fatalf("projects length = %d, want 1", len(projects))
	}
	got := projects[0].(map[string]any)
	want := map[string]any{
		"id":         "prj_1",
		"name":       "Ranger Creek",
		"company":    "Ranger Creek Power Partners",
		"stage":      "FEED",
		"confidence": 0.85,
		"sources":    []any{"ercot", "puct"},
		"updatedAt":  updatedAt.Format(time.RFC3339),
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("project = %#v, want %#v", got, want)
	}
	if st.calls != 1 {
		t.Fatalf("store calls = %d, want 1", st.calls)
	}
}

func TestProjectsFiltersByStage(t *testing.T) {
	st := &fakeStore{projects: []store.Project{
		{ID: "feed", Name: "Feed", Company: "A", Stage: "feed"},
		{ID: "concept", Name: "Concept", Company: "B", Stage: "concept"},
	}}

	data := requireNoErrors(t, execute(t, st,
		`query ($stage: Stage) { projects(stage: $stage) { id } }`,
		map[string]any{"stage": "FEED"},
	))
	got := data["projects"].([]any)
	if len(got) != 1 || got[0].(map[string]any)["id"] != "feed" {
		t.Fatalf("filtered projects = %#v", got)
	}
}

func TestProjectsNormalizesNilToEmptyList(t *testing.T) {
	data := requireNoErrors(t, execute(t, &fakeStore{}, `{ projects { id } }`, nil))
	if got := data["projects"].([]any); len(got) != 0 {
		t.Fatalf("projects = %#v, want empty list", got)
	}
}

func TestProjectByID(t *testing.T) {
	st := &fakeStore{projects: []store.Project{
		{ID: "prj_1", Name: "One", Company: "A"},
		{ID: "prj_2", Name: "Two", Company: "B"},
	}}

	data := requireNoErrors(t, execute(t, st,
		`query ($id: ID!) { project(id: $id) { id name } }`,
		map[string]any{"id": "prj_2"},
	))
	got := data["project"].(map[string]any)
	if got["id"] != "prj_2" || got["name"] != "Two" {
		t.Fatalf("project = %#v", got)
	}

	data = requireNoErrors(t, execute(t, st, `{ project(id: "missing") { id } }`, nil))
	if data["project"] != nil {
		t.Fatalf("missing project = %#v, want nil", data["project"])
	}
}

type fakeWatches struct {
	watches []watchstore.Watch
	added   []watchstore.Watch
	removed [][2]string
	err     error
}

func (f *fakeWatches) Add(_ context.Context, w watchstore.Watch) (watchstore.Watch, error) {
	if f.err != nil {
		return watchstore.Watch{}, f.err
	}
	w.CreatedAt = time.Date(2026, time.August, 8, 0, 0, 0, 0, time.UTC)
	f.added = append(f.added, w)
	return w, nil
}

func (f *fakeWatches) Remove(_ context.Context, userID, projectID string) error {
	f.removed = append(f.removed, [2]string{userID, projectID})
	return f.err
}

func (f *fakeWatches) List(_ context.Context, userID string) ([]watchstore.Watch, error) {
	if f.err != nil {
		return nil, f.err
	}
	var out []watchstore.Watch
	for _, w := range f.watches {
		if w.UserID == userID {
			out = append(out, w)
		}
	}
	return out, nil
}

func userContext(id string) context.Context {
	return userid.WithID(context.Background(), id)
}

func TestWatchesReturnsCallersList(t *testing.T) {
	createdAt := time.Date(2026, time.August, 8, 15, 4, 5, 0, time.UTC)
	w := &fakeWatches{watches: []watchstore.Watch{
		{UserID: "usr_abc", ProjectID: "prj_1", ProjectName: "Ranger Creek", CreatedAt: createdAt},
		{UserID: "usr_other", ProjectID: "prj_2", ProjectName: "Someone Else's", CreatedAt: createdAt},
	}}

	data := requireNoErrors(t, executeWith(t, Options{Watches: w}, userContext("usr_abc"),
		`{ watches { projectId projectName createdAt } }`, nil))
	got := data["watches"].([]any)
	want := []any{map[string]any{
		"projectId":   "prj_1",
		"projectName": "Ranger Creek",
		"createdAt":   createdAt.Format(time.RFC3339),
	}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("watches = %#v, want %#v", got, want)
	}
}

func TestWatchesIsEmptyWithoutStoreOrUser(t *testing.T) {
	for _, tc := range []struct {
		name string
		o    Options
		ctx  context.Context
	}{
		{"no store", Options{}, userContext("usr_abc")},
		{"no user", Options{Watches: &fakeWatches{watches: []watchstore.Watch{{UserID: "usr_abc", ProjectID: "prj_1"}}}}, context.Background()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := requireNoErrors(t, executeWith(t, tc.o, tc.ctx, `{ watches { projectId } }`, nil))
			if got := data["watches"].([]any); len(got) != 0 {
				t.Fatalf("watches = %#v, want empty list", got)
			}
		})
	}
}

func TestWatchProjectRecordsAgainstTheCaller(t *testing.T) {
	w := &fakeWatches{}
	data := requireNoErrors(t, executeWith(t, Options{Watches: w}, userContext("usr_abc"),
		`mutation { watchProject(projectId: "prj_1", projectName: "Ranger Creek") { projectId projectName } }`, nil))

	got := data["watchProject"].(map[string]any)
	if got["projectId"] != "prj_1" || got["projectName"] != "Ranger Creek" {
		t.Fatalf("watchProject = %#v", got)
	}
	if len(w.added) != 1 || w.added[0].UserID != "usr_abc" {
		t.Fatalf("added = %#v", w.added)
	}
}

func TestUnwatchProjectRemovesForTheCaller(t *testing.T) {
	w := &fakeWatches{}
	data := requireNoErrors(t, executeWith(t, Options{Watches: w}, userContext("usr_abc"),
		`mutation { unwatchProject(projectId: "prj_1") }`, nil))

	if data["unwatchProject"] != true {
		t.Fatalf("unwatchProject = %#v", data["unwatchProject"])
	}
	if len(w.removed) != 1 || w.removed[0] != [2]string{"usr_abc", "prj_1"} {
		t.Fatalf("removed = %#v", w.removed)
	}
}

func TestWatchMutationsRequireStoreAndUser(t *testing.T) {
	for _, tc := range []struct {
		name string
		o    Options
		ctx  context.Context
	}{
		{"no store", Options{}, userContext("usr_abc")},
		{"no user", Options{Watches: &fakeWatches{}}, context.Background()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, mutation := range []string{
				`mutation { watchProject(projectId: "prj_1") { projectId } }`,
				`mutation { unwatchProject(projectId: "prj_1") }`,
			} {
				if result := executeWith(t, tc.o, tc.ctx, mutation, nil); len(result.Errors) == 0 {
					t.Fatalf("%q unexpectedly succeeded", mutation)
				}
			}
		})
	}
}

func TestWatchResolversPropagateStoreErrors(t *testing.T) {
	w := &fakeWatches{err: errors.New("watches unavailable")}
	for _, query := range []string{
		`{ watches { projectId } }`,
		`mutation { watchProject(projectId: "prj_1") { projectId } }`,
		`mutation { unwatchProject(projectId: "prj_1") }`,
	} {
		result := executeWith(t, Options{Watches: w}, userContext("usr_abc"), query, nil)
		if len(result.Errors) != 1 || result.Errors[0].Message != "watches unavailable" {
			t.Fatalf("errors for %q = %#v", query, result.Errors)
		}
	}
}

func TestProjectQueriesPropagateStoreErrors(t *testing.T) {
	for _, query := range []string{
		`{ projects { id } }`,
		`{ project(id: "prj_1") { id } }`,
	} {
		result := execute(t, &fakeStore{err: errors.New("store unavailable")}, query, nil)
		if len(result.Errors) != 1 || result.Errors[0].Message != "store unavailable" {
			t.Fatalf("errors for %q = %#v", query, result.Errors)
		}
	}
}
