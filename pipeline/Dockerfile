# Scheduled data-pipeline image: syncs crawler snapshots from S3, rebuilds the
# graph + site JSON payloads, publishes them back to S3 (see run.sh).
# Build from the repo root:  docker build -f pipeline/Dockerfile -t pipeline .
FROM python:3.13-slim

RUN pip install --no-cache-dir awscli

WORKDIR /app
# Copy every builder by glob rather than by name: teammates add build_*.py
# steps regularly, and an image missing one aborts the whole run under set -e.
COPY pipeline/*.py pipeline/curated-page-data.json pipeline/run.sh /app/pipeline/
RUN chmod +x /app/pipeline/run.sh && mkdir -p /app/web/public/data /app/pipeline/out

ENTRYPOINT ["/app/pipeline/run.sh"]
