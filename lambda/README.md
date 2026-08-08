# Go application and Lambdas

Go application deployed as multiple AWS Lambda functions (ARM64 /
`provided.al2023`) via `infra/cloudformation.template`.

## Functions

| Function | Entry point  | Trigger                       | Purpose |
|----------|--------------|-------------------------------|---------|
| `api` | `cmd/api` | API Gateway HTTP API | Serves the embedded Svelte app, GraphQL, and `/health` |
| `ingest` | `cmd/ingest` | EventBridge schedule (15 min) | Pulls public sources into DynamoDB |

The API Gateway is a pure proxy. The Svelte frontend, GraphQL API, and health
check are public and served by the same Go Lambda.

## Build & deploy

From the repo root:

```sh
make build                 # check/build web, test/vet Go, build Lambda zips
scripts/build-web.sh       # frontend only
scripts/build-lambda.sh    # requires web/dist; Lambda artifacts only
```

CI uploads `lambda/build/{api,ingest}.zip`, the CloudFormation template, and
deployment parameters with `scripts/deploy.sh`. The API binary embeds
`web/dist`, serving the frontend and backend as one application.

## Adding a function

1. Create `cmd/<name>/main.go` with a `lambda.Start` handler.
2. Add the build to `scripts/build-lambda.sh`.
3. Add an `AWS::Lambda::Function` resource to
   `infra/cloudformation.template` and upload its zip in `scripts/deploy.sh`.
