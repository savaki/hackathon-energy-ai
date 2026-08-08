// Package app assembles the HTTP handler shared by the api Lambda and the
// local dev server: auth endpoints, the GraphQL API, the health check, and
// the embedded web frontend, with session protection applied to GraphQL.
package app

import (
	"errors"
	"net/http"

	"github.com/graphql-go/handler"

	"github.com/savaki/hackathon-energy-ai/lambda/internal/auth"
	"github.com/savaki/hackathon-energy-ai/lambda/internal/gql"
	"github.com/savaki/hackathon-energy-ai/lambda/internal/webapp"
)

type Options struct {
	Store gql.Store
	Auth  *auth.Service
	// GraphiQL enables the in-browser IDE on /graphql (local dev only).
	GraphiQL bool
}

func New(o Options) (http.Handler, error) {
	if o.Auth == nil {
		return nil, errors.New("auth service is required")
	}

	schema, err := gql.NewSchema(o.Store)
	if err != nil {
		return nil, err
	}
	gqlHandler := handler.New(&handler.Config{
		Schema:   &schema,
		Pretty:   o.GraphiQL,
		GraphiQL: o.GraphiQL,
	})

	// OAuth endpoints and the frontend are public. The frontend can render a
	// signed-out state and explicitly initiate login; only application data is
	// protected.
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"status":"ok"}`))
	})
	mux.Handle("GET /login", o.Auth.LoginHandler())
	mux.Handle("GET /callback", o.Auth.CallbackHandler())
	mux.Handle("GET /logout", o.Auth.LogoutHandler())
	protectedGraphQL := o.Auth.Protect(gqlHandler)
	mux.Handle("GET /graphql", protectedGraphQL)
	mux.Handle("POST /graphql", protectedGraphQL)
	mux.Handle("GET /", webapp.Handler())
	return mux, nil
}
