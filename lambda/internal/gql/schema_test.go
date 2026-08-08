package gql

import (
	"testing"

	"github.com/graphql-go/graphql"
)

func TestSchemaHealth(t *testing.T) {
	schema, err := NewSchema(nil)
	if err != nil {
		t.Fatalf("build schema: %v", err)
	}

	result := graphql.Do(graphql.Params{
		Schema:        schema,
		RequestString: `{ health }`,
	})
	if len(result.Errors) > 0 {
		t.Fatalf("query errors: %v", result.Errors)
	}

	data := result.Data.(map[string]any)
	if data["health"] != "ok" {
		t.Fatalf("health = %v, want ok", data["health"])
	}
}
