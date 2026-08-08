// Package gql defines the GraphQL schema served by the api lambda.
package gql

import (
	"context"
	"errors"
	"time"

	"github.com/graphql-go/graphql"

	"github.com/savaki/hackathon-energy-ai/lambda/internal/store"
	"github.com/savaki/hackathon-energy-ai/lambda/internal/userid"
	"github.com/savaki/hackathon-energy-ai/lambda/internal/watchstore"
)

// Store is the data access the schema needs; satisfied by *store.Store and
// by in-memory stores in local dev.
type Store interface {
	List(ctx context.Context) ([]store.Project, error)
}

// Watches is the watch-list access the schema needs; satisfied by
// *watchstore.Store and by in-memory stores in local dev.
type Watches interface {
	Add(ctx context.Context, w watchstore.Watch) (watchstore.Watch, error)
	Remove(ctx context.Context, userID, projectID string) error
	List(ctx context.Context, userID string) ([]watchstore.Watch, error)
}

// Options carries the backing stores for the schema's resolvers. A nil store
// degrades that part of the graph rather than failing schema construction, so
// the app still boots when a table is not configured.
type Options struct {
	Store   Store
	Watches Watches
}

var errWatchUnavailable = errors.New("watch list unavailable: no watches table configured")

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

var watchType = graphql.NewObject(graphql.ObjectConfig{
	Name:        "Watch",
	Description: "A project on the caller's watch list.",
	Fields: graphql.Fields{
		"projectId": &graphql.Field{
			Type: graphql.NewNonNull(graphql.ID),
			Resolve: func(p graphql.ResolveParams) (any, error) {
				return p.Source.(watchstore.Watch).ProjectID, nil
			},
		},
		"projectName": &graphql.Field{
			Type: graphql.NewNonNull(graphql.String),
			Resolve: func(p graphql.ResolveParams) (any, error) {
				return p.Source.(watchstore.Watch).ProjectName, nil
			},
		},
		"createdAt": &graphql.Field{
			Type: graphql.NewNonNull(graphql.String),
			Resolve: func(p graphql.ResolveParams) (any, error) {
				return p.Source.(watchstore.Watch).CreatedAt.Format(time.RFC3339), nil
			},
		},
	},
})

// NewSchema builds the executable schema with resolvers backed by the stores.
func NewSchema(o Options) (graphql.Schema, error) {
	s := o.Store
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
			"watches": &graphql.Field{
				Type:        graphql.NewNonNull(graphql.NewList(graphql.NewNonNull(watchType))),
				Description: "Projects the caller is watching, most recently added first.",
				Resolve: func(p graphql.ResolveParams) (any, error) {
					if o.Watches == nil {
						return []watchstore.Watch{}, nil
					}
					watches, err := o.Watches.List(p.Context, userid.FromContext(p.Context))
					if err != nil {
						return nil, err
					}
					if watches == nil {
						watches = []watchstore.Watch{}
					}
					return watches, nil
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

	mutation := graphql.NewObject(graphql.ObjectConfig{
		Name: "Mutation",
		Fields: graphql.Fields{
			"watchProject": &graphql.Field{
				Type:        graphql.NewNonNull(watchType),
				Description: "Add a project to the caller's watch list.",
				Args: graphql.FieldConfigArgument{
					"projectId":   &graphql.ArgumentConfig{Type: graphql.NewNonNull(graphql.ID)},
					"projectName": &graphql.ArgumentConfig{Type: graphql.String},
				},
				Resolve: func(p graphql.ResolveParams) (any, error) {
					user, err := watcher(o.Watches, p)
					if err != nil {
						return nil, err
					}
					name, _ := p.Args["projectName"].(string)
					return o.Watches.Add(p.Context, watchstore.Watch{
						UserID:      user,
						ProjectID:   p.Args["projectId"].(string),
						ProjectName: name,
					})
				},
			},
			"unwatchProject": &graphql.Field{
				Type:        graphql.NewNonNull(graphql.Boolean),
				Description: "Remove a project from the caller's watch list.",
				Args: graphql.FieldConfigArgument{
					"projectId": &graphql.ArgumentConfig{Type: graphql.NewNonNull(graphql.ID)},
				},
				Resolve: func(p graphql.ResolveParams) (any, error) {
					user, err := watcher(o.Watches, p)
					if err != nil {
						return nil, err
					}
					if err := o.Watches.Remove(p.Context, user, p.Args["projectId"].(string)); err != nil {
						return nil, err
					}
					return true, nil
				},
			},
		},
	})

	return graphql.NewSchema(graphql.SchemaConfig{Query: query, Mutation: mutation})
}

// watcher returns the caller's user id, rejecting mutations that have no
// watch store or no identity to attach the watch to.
func watcher(w Watches, p graphql.ResolveParams) (string, error) {
	if w == nil {
		return "", errWatchUnavailable
	}
	user := userid.FromContext(p.Context)
	if user == "" {
		return "", errors.New("no user session on this request")
	}
	return user, nil
}
