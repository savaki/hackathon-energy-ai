# Backend Lambdas

Go application deployed as multiple AWS Lambda functions (ARM64 /
`provided.al2023`) via the CloudFormation template at the repo root
(`template.yml`).

## Functions

| Function | Entry point      | Trigger                        | Purpose                                        |
|----------|------------------|--------------------------------|------------------------------------------------|
| `api`    | `cmd/api`        | Lambda Function URL            | Serves project data (`GET /projects`, `/health`) |
| `ingest` | `cmd/ingest`     | EventBridge schedule (15 min)  | Pulls public sources into DynamoDB             |

Shared code lives in `internal/` (currently `internal/store`, the DynamoDB
access layer for the projects table).

## Build & deploy

From the repo root:

```sh
make build                             # cross-compile all functions for linux/arm64
make deploy ARTIFACT_BUCKET=my-bucket  # package + deploy the CloudFormation stack
```

`aws cloudformation package` zips each `lambda/build/<fn>/bootstrap` binary,
uploads it to the artifact bucket, and `aws cloudformation deploy` creates or
updates the `energy-ai` stack. Stack outputs include the API's Function URL.

## Adding a function

1. Create `cmd/<name>/main.go` with a `lambda.Start` handler.
2. Add `<name>` to `FUNCTIONS` in the root `Makefile`.
3. Add an `AWS::Serverless::Function` resource in `template.yml` with
   `CodeUri: lambda/build/<name>`.
