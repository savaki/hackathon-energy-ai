// Package gql defines the GraphQL schema served by the api lambda.
package gql

import (
	"context"
	"time"

	"github.com/graphql-go/graphql"

	"github.com/savaki/hackathon-energy-ai/lambda/internal/store"
)

// Store is the data access the schema needs; satisfied by *store.Store and
// by in-memory stores in local dev.
type Store interface {
	List(ctx context.Context) ([]store.Project, error)
}

var stageEnum = graphql.NewEnum(graphql.EnumConfig{
	Name: "Stage",
	Values: graphql.EnumValueConfigMap{
		"CONCEPT":      &graphql.EnumValueConfig{Value: "concept"},
		"FEL1":         &graphql.EnumValueConfig{Value: "fel1"},
		"FEL2":         &graphql.EnumValueConfig{Value: "fel2"},
		"FEED":         &graphql.EnumValueConfig{Value: "feed"},
		"IA":           &graphql.EnumValueConfig{Value: "ia"},
		"FID":          &graphql.EnumValueConfig{Value: "fid"},
		"CONSTRUCTION": &graphql.EnumValueConfig{Value: "construction"},
		"COD":          &graphql.EnumValueConfig{Value: "cod"},
	},
})

var projectType = graphql.NewObject(graphql.ObjectConfig{
	Name: "Project",
	Fields: graphql.Fields{
		"id":         &graphql.Field{Type: graphql.NewNonNull(graphql.ID)},
		"name":       &graphql.Field{Type: graphql.NewNonNull(graphql.String)},
		"company":    &graphql.Field{Type: graphql.NewNonNull(graphql.String)},
		"stage":      &graphql.Field{Type: stageEnum},
		"confidence": &graphql.Field{Type: graphql.Float},
		"sources":    &graphql.Field{Type: graphql.NewList(graphql.NewNonNull(graphql.String))},
		"updatedAt": &graphql.Field{
			Type: graphql.String,
			Resolve: func(p graphql.ResolveParams) (any, error) {
				return p.Source.(store.Project).UpdatedAt.Format(time.RFC3339), nil
			},
		},
	},
})

// NewSchema builds the executable schema with resolvers backed by the store.
func NewSchema(s Store) (graphql.Schema, error) {
	query := graphql.NewObject(graphql.ObjectConfig{
		Name: "Query",
		Fields: graphql.Fields{
			"projects": &graphql.Field{
				Type:        graphql.NewNonNull(graphql.NewList(graphql.NewNonNull(projectType))),
				Description: "All projects, optionally filtered by stage.",
				Args: graphql.FieldConfigArgument{
					"stage": &graphql.ArgumentConfig{Type: stageEnum},
				},
				Resolve: func(p graphql.ResolveParams) (any, error) {
					projects, err := s.List(p.Context)
					if err != nil {
						return nil, err
					}
					if stage, ok := p.Args["stage"].(string); ok {
						filtered := make([]store.Project, 0, len(projects))
						for _, pr := range projects {
							if pr.Stage == stage {
								filtered = append(filtered, pr)
							}
						}
						projects = filtered
					}
					if projects == nil {
						projects = []store.Project{}
					}
					return projects, nil
				},
			},
			"project": &graphql.Field{
				Type:        projectType,
				Description: "A single project by id.",
				Args: graphql.FieldConfigArgument{
					"id": &graphql.ArgumentConfig{Type: graphql.NewNonNull(graphql.ID)},
				},
				Resolve: func(p graphql.ResolveParams) (any, error) {
					id := p.Args["id"].(string)
					projects, err := s.List(p.Context)
					if err != nil {
						return nil, err
					}
					for _, pr := range projects {
						if pr.ID == id {
							return pr, nil
						}
					}
					return nil, nil
				},
			},
			"health": &graphql.Field{
				Type: graphql.NewNonNull(graphql.String),
				Resolve: func(graphql.ResolveParams) (any, error) {
					return "ok", nil
				},
			},
		},
	})

	return graphql.NewSchema(graphql.SchemaConfig{Query: query})
}
