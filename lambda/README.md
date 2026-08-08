# Go application and Lambdas

Go application deployed as multiple AWS Lambda functions (ARM64 /
`provided.al2023`) via `infra/cloudformation.template`.

## Functions

| Function | Entry point  | Trigger                       | Purpose |
|----------|--------------|-------------------------------|---------|
| `api` | `cmd/api` | API Gateway HTTP API | Serves the embedded Svelte app, GraphQL, and `/health` |
| `ingest` | `cmd/ingest` | None (legacy/manual) | Original placeholder ingest Lambda |
| `fetch-dispatch` | `cmd/fetch-dispatch` | `fetch_jobs` DynamoDB stream | Turns request rows into versioned SQS jobs |
| `fetch-worker` | `cmd/fetch-worker` | Fetch SQS queue | Saves PUCT records to S3, evaluates them with Google ADK + OpenAI, and writes signals to DynamoDB |

The API Gateway is a pure proxy. The Svelte frontend, GraphQL API, and health
check are public and served by the same Go Lambda.

## Build & deploy

From the repo root:

```sh
scripts/build.sh           # canonical full build; does not require make
make build                 # optional convenience wrapper
scripts/build-web.sh       # frontend only
scripts/build-lambda.sh    # requires web/dist; Lambda artifacts only
```

CI uploads `lambda/build/{api,ingest,fetch-dispatch,fetch-worker}.zip`, the CloudFormation template, and
deployment parameters with `scripts/deploy.sh`. The API binary embeds
`web/dist`, serving the frontend and backend as one application.

The shared Secrets Manager value named `{env}/hackathon-energy-ai` must contain
an `openai_api_key` JSON field. The key is loaded by `fetch-worker` at cold
start; it is never passed as a Lambda environment variable.

## Fetch flow

There is one schedule: weekday EventBridge Scheduler writes a `req_...` item
to `{env}-hackathon-energy-ai--fetch_jobs`. The stream dispatcher versions a
natural `job_...` item and sends it to SQS. The worker writes:

- Original PUCT HTML to `s3://{env}-hackathon-energy-ai--data/raw/puct/daily_filing/YYYY/MM/DD/{sha12}-daily-{from}_{to}.html`.
- One source-only OpenAI input per filing to `s3://{env}-hackathon-energy-ai--data/records/puct/daily_filing/dt=YYYY-MM-DD/{record_id}.json`.
- One evaluated row to `{env}-hackathon-energy-ai--projects`, keyed by `pk=SIGNAL#puct#{record_id}`, `sk=SIGNAL`, with `raw_record_s3_key` pointing to the exact S3 input.

All persisted field names are snake_case. To request a day manually, run
`make fetch SCOPE=YYYY-MM-DD`; it enters the same table-driven protocol as the
schedule.

## Adding a function

1. Create `cmd/<name>/main.go` with a `lambda.Start` handler.
2. Add the build to `scripts/build-lambda.sh`.
3. Add an `AWS::Lambda::Function` resource to
   `infra/cloudformation.template` and upload its zip in `scripts/deploy.sh`.
