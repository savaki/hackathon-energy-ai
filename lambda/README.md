# Go application and Lambdas

Go application deployed as multiple AWS Lambda functions (ARM64 /
`provided.al2023`) via `infra/cloudformation.template`.

## Functions

| Function | Entry point  | Trigger                       | Purpose |
|----------|--------------|-------------------------------|---------|
| `api` | `cmd/api` | API Gateway HTTP API | Serves the embedded Svelte app, Auth0 routes, GraphQL, and `/health` |
| `ingest` | `cmd/ingest` | EventBridge schedule (15 min) | Pulls public sources into DynamoDB |

The API Gateway is a pure proxy. The Go app performs the server-side Auth0
Authorization Code flow and protects `/graphql` with an HMAC-signed,
`HttpOnly` session cookie. The frontend remains public so it can render a
signed-out state and link to `/login`; `/health`, `/login`, `/callback`, and
`/logout` are also public routes.

## Auth0 configuration

The deployed API loads `${Env}/hackathon-energy-ai` from Secrets Manager. Its
JSON value must contain four non-empty string properties:

```json
{
  "auth0_domain": "tenant.example.auth0.com",
  "auth0_client_id": "...",
  "auth0_client_secret": "...",
  "session_secret": "at least 32 random bytes"
}
```

Configure the Auth0 application as a **Regular Web Application** with:

- Allowed Callback URL: `https://<DomainName>/callback`
- Allowed Logout URL: `https://<DomainName>/`
- Authorization Code grant enabled

The stack and secret always live in `us-west-2`. Rotating `session_secret`
invalidates existing sessions after the warm Lambda processes that cache the
secret have been recycled (for example, by a function update).

## Build & deploy

From the repo root:

```sh
make build                 # check/build web, test/vet Go, build Lambda zips
scripts/build-web.sh       # frontend only
scripts/build-lambda.sh    # requires web/dist; Lambda artifacts only
```

CI uploads `lambda/build/{api,ingest}.zip`, the CloudFormation template, and
deployment parameters with `scripts/deploy.sh`. The API binary embeds
`web/dist`, keeping the frontend and session cookie on the same origin.

For local development, `cmd/server` defaults `AUTH_DISABLED=true`, uses a stub
user, and does not contact Auth0 or Secrets Manager. Set `AUTH_DISABLED=false`,
`SECRET_NAME`, `BASE_URL`, and `AWS_REGION=us-west-2` explicitly to exercise
real login.

## Adding a function

1. Create `cmd/<name>/main.go` with a `lambda.Start` handler.
2. Add the build to `scripts/build-lambda.sh`.
3. Add an `AWS::Lambda::Function` resource to
   `infra/cloudformation.template` and upload its zip in `scripts/deploy.sh`.
