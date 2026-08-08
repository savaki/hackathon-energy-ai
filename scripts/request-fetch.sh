#!/usr/bin/env bash
set -euo pipefail

# Manually enters the fetch protocol by inserting a request row. The stream
# dispatcher, SQS worker, S3 capture, and OpenAI evaluation are identical to
# the scheduled path.
env_name="${ENV:-dev}"
repo="${REPO:-hackathon-energy-ai}"
scope="${SCOPE:-$(date -u +%F)}"
table="${env_name}-${repo}--fetch_jobs"
request_id="req_manual_$(date -u +%Y%m%dT%H%M%SZ)_$$"

if [[ ! "$scope" =~ ^[0-9]{4}-[0-9]{2}-[0-9]{2}$ ]]; then
  echo "SCOPE must be YYYY-MM-DD" >&2
  exit 1
fi

aws dynamodb put-item \
  --table-name "$table" \
  --item "{\"pk\":{\"S\":\"${request_id}\"},\"source\":{\"S\":\"puct.daily\"},\"scope\":{\"S\":\"${scope}\"},\"requested_by\":{\"S\":\"manual\"}}"

echo "Requested puct.daily for ${scope}: ${table}/${request_id}"
