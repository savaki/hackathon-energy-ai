#!/usr/bin/env bash
set -euo pipefail

# Uploads deploy artifacts to the aws-deployer artifact bucket
# (single-account mode, see github.com/savaki/aws-deployer).
# aws-deployer reacts to the cloudformation-params.json upload, so it is
# written LAST — it triggers the deploy of stack {env}-{repo}.
# Requires AWS credentials plus BUCKET, GITHUB_RUN_NUMBER, GITHUB_SHA,
# and GITHUB_REF_NAME (provided by the workflow).

root="$(cd "$(dirname "$0")/.." && pwd)"

# This project is deployed exclusively in us-west-2. Export both variables so
# every AWS CLI call uses the project region even when a developer's default
# profile points somewhere else.
deploy_region="us-west-2"
export AWS_REGION="$deploy_region"
export AWS_DEFAULT_REGION="$deploy_region"

bucket="${BUCKET:?BUCKET is not set}"
repo="${REPO:-hackathon-energy-ai}"
env="${ENV:-dev}"
domain="${DOMAIN:-candid-hackathon.mattho.dev}"
hosted_zone_id="${HOSTED_ZONE_ID:-Z078865020CTFQT8RP6RZ}" # mattho.dev
contact_email="${CONTACT_EMAIL:-hackathon-energy-ai@mattho.dev}"
openai_model="${OPENAI_MODEL:-gpt-5-mini}"

build="${GITHUB_RUN_NUMBER:?GITHUB_RUN_NUMBER is not set}"
sha="${GITHUB_SHA:?GITHUB_SHA is not set}"
version="${build}.${sha:0:6}"
prefix="${repo}/${GITHUB_REF_NAME:?GITHUB_REF_NAME is not set}/${version}"

echo "Uploading s3://${bucket}/${prefix}/ -> stack ${env}-${repo} in ${deploy_region}"

aws s3 cp "$root/lambda/build/api.zip" "s3://${bucket}/${prefix}/api.zip"
aws s3 cp "$root/lambda/build/ingest.zip" "s3://${bucket}/${prefix}/ingest.zip"
aws s3 cp "$root/lambda/build/fetch-dispatch.zip" "s3://${bucket}/${prefix}/fetch-dispatch.zip"
aws s3 cp "$root/lambda/build/fetch-worker.zip" "s3://${bucket}/${prefix}/fetch-worker.zip"
aws s3 cp "$root/infra/cloudformation.template" \
  "s3://${bucket}/${prefix}/cloudformation.template"

params="$(mktemp)"
cat > "$params" <<EOF
{
  "Env": "${env}",
  "Version": "${version}",
  "LambdaBucket": "${bucket}",
  "ApiLambdaKey": "${prefix}/api.zip",
  "IngestLambdaKey": "${prefix}/ingest.zip",
  "FetchDispatchLambdaKey": "${prefix}/fetch-dispatch.zip",
  "FetchWorkerLambdaKey": "${prefix}/fetch-worker.zip",
  "ContactEmail": "${contact_email}",
  "OpenAIModel": "${openai_model}",
  "DomainName": "${domain}",
  "HostedZoneId": "${hosted_zone_id}"
}
EOF
aws s3 cp "$params" "s3://${bucket}/${prefix}/cloudformation-params.json"

echo "Uploaded. aws-deployer will create/update stack ${env}-${repo}."
