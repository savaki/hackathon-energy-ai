// Package app assembles the HTTP handler shared by the api Lambda and the
// local dev server: the GraphQL API, health check, and embedded web frontend.
package app

import (
	"net/http"

	"github.com/graphql-go/handler"

	"github.com/savaki/hackathon-energy-ai/lambda/internal/gql"
	"github.com/savaki/hackathon-energy-ai/lambda/internal/webapp"
)

type Options struct {
	Store gql.Store
	// GraphiQL enables the in-browser IDE on /graphql (local dev only).
	GraphiQL bool
}

func New(o Options) (http.Handler, error) {
	schema, err := gql.NewSchema(o.Store)
	if err != nil {
		return nil, err
	}
	gqlHandler := handler.New(&handler.Config{
		Schema:   &schema,
		Pretty:   o.GraphiQL,
		GraphiQL: o.GraphiQL,
	})

	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"status":"ok"}`))
	})
	mux.Handle("GET /graphql", gqlHandler)
	mux.Handle("POST /graphql", gqlHandler)
	mux.Handle("GET /", webapp.Handler())
	return mux, nil
}
