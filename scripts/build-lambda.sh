#!/usr/bin/env bash
set -euo pipefail

# Builds the Go Lambdas for linux/arm64 (provided.al2023) and zips each
# one as lambda/build/{fn}.zip for upload by scripts/deploy.sh.

cd "$(dirname "$0")/../lambda"

# Embed the built web app so the Lambda serves the unified application from a
# single artifact. `scripts/build.sh` creates this output first; failing here
# prevents a deployable API artifact from silently containing only the
# committed placeholder.
if [ ! -f ../web/dist/index.html ]; then
  echo "web/dist/index.html is missing; run scripts/build-web.sh first" >&2
  exit 1
fi

rm -rf internal/webapp/dist
mkdir -p internal/webapp/dist
cp -R ../web/dist/. internal/webapp/dist/
touch internal/webapp/dist/.keep

go vet ./...
go test ./...

for fn in api ingest fetch-dispatch fetch-worker; do
  echo "building $fn (linux/arm64)"
  CGO_ENABLED=0 GOOS=linux GOARCH=arm64 \
    go build -buildvcs=false -tags lambda.norpc -trimpath -ldflags='-s -w' \
    -o "build/$fn/bootstrap" "./cmd/$fn"
  (cd "build/$fn" && zip -q -j "../$fn.zip" bootstrap)
done
