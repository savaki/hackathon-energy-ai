#!/usr/bin/env bash
# Deploys the scheduled data pipeline (infra/pipeline-schedule.template): seeds
# the S3 inputs, creates the stack, pushes the image, and runs one verification
# pass. Idempotent — safe to re-run.
#
# The stack is deliberately separate from the aws-deployer-managed application
# stack ({env}-hackathon-energy-ai): nothing here creates, updates, or deletes a
# resource that stack owns. The only shared resource is the data bucket, which
# this pipeline reads and writes under its own prefixes (crawler-input/, site/,
# pipeline-out/) — never under raw/, where the fetch Lambdas write.
set -euo pipefail

export AWS_REGION="${AWS_REGION:-us-west-2}"
env_name="${ENV:-dev}"
bucket="${env_name}-hackathon-energy-ai--data"
stack="${env_name}-hackathon-energy-ai--pipeline-schedule"
repo_name="${env_name}-hackathon-energy-ai--pipeline"
root="$(cd "$(dirname "$0")/.." && pwd)"
b="s3://${bucket}"

echo "== 0/5 preflight"
account="$(aws sts get-caller-identity --query Account --output text)" || {
  echo "AWS credentials are not valid. Run your SSO/login first." >&2; exit 1; }
aws s3api head-bucket --bucket "$bucket" >/dev/null 2>&1 || {
  echo "data bucket ${bucket} not reachable — is the app stack deployed?" >&2; exit 1; }
docker info >/dev/null 2>&1 || { echo "Docker daemon is not running." >&2; exit 1; }
registry="${account}.dkr.ecr.${AWS_REGION}.amazonaws.com"
echo "account=${account} region=${AWS_REGION} bucket=${bucket}"

echo "== 1/5 seed ${b}/crawler-input/ (~140MB first run, incremental after)"
aws s3 cp "$root/tmp/energy-hackathon/crawler/fetch-20260808/active-projects/candidate-index.csv" \
  "$b/crawler-input/crawler/fetch-20260808/active-projects/candidate-index.csv" --only-show-errors
aws s3 sync "$root/tmp/energy-hackathon/crawler/content/records" \
  "$b/crawler-input/crawler/content/records" --only-show-errors
aws s3 sync "$root/tmp/energy-hackathon/crawler/fetch-20260808/data/records" \
  "$b/crawler-input/crawler/fetch-20260808/data/records" --only-show-errors
aws s3 sync "$root/tmp/energy-hackathon/extract" "$b/crawler-input/extract" \
  --only-show-errors --exclude "*.pyc"
# LLM-derived artifacts the container consumes but never regenerates. Without
# reasons.json the origination feed loses every "why this matters" line.
for f in "$root"/pipeline/out/verdicts*.jsonl \
         "$root"/pipeline/out/alias_pairs.json \
         "$root"/pipeline/out/reasons.json; do
  [ -f "$f" ] && aws s3 cp "$f" "$b/crawler-input/adjudications/$(basename "$f")" --only-show-errors
done

echo "== 2/5 deploy stack ${stack} (creates its own VPC, ECR, cluster, task, schedule)"
aws cloudformation deploy \
  --stack-name "$stack" \
  --template-file "$root/infra/pipeline-schedule.template" \
  --capabilities CAPABILITY_IAM \
  --parameter-overrides Env="$env_name" DataBucketName="$bucket"

out() { aws cloudformation describe-stacks --stack-name "$stack" \
  --query "Stacks[0].Outputs[?OutputKey=='$1'].OutputValue" --output text; }
subnets="$(out SubnetIds)"

echo "== 3/5 build and push ${registry}/${repo_name}:latest"
aws ecr get-login-password | docker login --username AWS --password-stdin "$registry"
docker build --platform linux/arm64 -f "$root/pipeline/Dockerfile" \
  -t "${registry}/${repo_name}:latest" "$root"
docker push "${registry}/${repo_name}:latest"

echo "== 4/5 one-off verification run"
cluster="$(out ClusterName)"
sg="$(out SecurityGroupId)"
taskdef="$(aws ecs list-task-definitions --family-prefix "${env_name}-hackathon-energy-ai--pipeline" \
  --sort DESC --query 'taskDefinitionArns[0]' --output text)"
task_arn="$(aws ecs run-task --cluster "$cluster" --launch-type FARGATE \
  --task-definition "$taskdef" \
  --network-configuration "awsvpcConfiguration={subnets=[${subnets}],securityGroups=[${sg}],assignPublicIp=ENABLED}" \
  --query 'tasks[0].taskArn' --output text)"
echo "started ${task_arn##*/} — waiting (first run pulls the image, allow a few minutes)"
aws ecs wait tasks-stopped --cluster "$cluster" --tasks "$task_arn"
exit_code="$(aws ecs describe-tasks --cluster "$cluster" --tasks "$task_arn" \
  --query 'tasks[0].containers[0].exitCode' --output text)"
echo "container exit code: ${exit_code}"
echo "logs: aws logs tail /ecs/${env_name}-hackathon-energy-ai--pipeline --since 10m"

echo "== 5/5 published payloads"
aws s3 ls "${b}/site/" --recursive || true
if [ "$exit_code" = "0" ]; then
  echo "OK — pipeline runs hourly via EventBridge Scheduler."
else
  echo "FAILED — inspect the log group above; the hourly schedule is live regardless." >&2
  exit 1
fi
