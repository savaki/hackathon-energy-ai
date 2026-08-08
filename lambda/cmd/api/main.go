// api serves project data to the web frontend via a Lambda Function URL.
package main

import (
	"context"
	"encoding/json"
	"log"
	"net/http"

	"github.com/aws/aws-lambda-go/events"
	"github.com/aws/aws-lambda-go/lambda"
	"github.com/graphql-go/graphql"

	"github.com/savaki/hackathon-energy-ai/lambda/internal/gql"
	"github.com/savaki/hackathon-energy-ai/lambda/internal/store"
)

type handler struct {
	schema graphql.Schema
}

type graphqlRequest struct {
	Query         string         `json:"query"`
	OperationName string         `json:"operationName"`
	Variables     map[string]any `json:"variables"`
}

func (h *handler) handle(ctx context.Context, req events.LambdaFunctionURLRequest) (events.LambdaFunctionURLResponse, error) {
	method := req.RequestContext.HTTP.Method

	// CORS preflight for the browser client.
	if method == http.MethodOptions {
		return respond(http.StatusNoContent, nil)
	}

	switch method + " " + req.RawPath {
	case "POST /graphql":
		var gr graphqlRequest
		if err := json.Unmarshal([]byte(req.Body), &gr); err != nil {
			return respond(http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		}

		result := graphql.Do(graphql.Params{
			Schema:         h.schema,
			RequestString:  gr.Query,
			OperationName:  gr.OperationName,
			VariableValues: gr.Variables,
			Context:        ctx,
		})
		for _, e := range result.Errors {
			log.Printf("graphql error: %v", e)
		}
		return respond(http.StatusOK, result)

	case "GET /health":
		return respond(http.StatusOK, map[string]string{"status": "ok"})

	default:
		return respond(http.StatusNotFound, map[string]string{"error": "not found"})
	}
}

func respond(status int, body any) (events.LambdaFunctionURLResponse, error) {
	resp := events.LambdaFunctionURLResponse{
		StatusCode: status,
		Headers: map[string]string{
			"Content-Type":                 "application/json",
			"Access-Control-Allow-Origin":  "*",
			"Access-Control-Allow-Methods": "GET, POST, OPTIONS",
			"Access-Control-Allow-Headers": "Content-Type",
		},
	}
	if body == nil {
		return resp, nil
	}

	data, err := json.Marshal(body)
	if err != nil {
		return events.LambdaFunctionURLResponse{}, err
	}
	resp.Body = string(data)
	return resp, nil
}

func main() {
	ctx := context.Background()

	s, err := store.New(ctx)
	if err != nil {
		log.Fatalf("init store: %v", err)
	}

	schema, err := gql.NewSchema(s)
	if err != nil {
		log.Fatalf("build schema: %v", err)
	}

	h := &handler{schema: schema}
	lambda.Start(h.handle)
}
