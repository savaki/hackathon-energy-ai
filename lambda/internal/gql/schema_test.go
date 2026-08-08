package gql

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/graphql-go/graphql"

	"github.com/savaki/hackathon-energy-ai/lambda/internal/store"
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
	schema, err := NewSchema(st)
	if err != nil {
		t.Fatalf("build schema: %v", err)
	}
	return graphql.Do(graphql.Params{
		Schema:         schema,
		RequestString:  query,
		VariableValues: variables,
		Context:        context.Background(),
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
