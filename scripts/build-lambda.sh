#!/usr/bin/env bash
set -euo pipefail

# Builds the Go Lambdas for linux/arm64 (provided.al2023) and zips each
# one as lambda/build/{fn}.zip for upload by scripts/deploy.sh.

cd "$(dirname "$0")/../lambda"

go vet ./...
go test ./...

for fn in api ingest; do
  echo "building $fn (linux/arm64)"
  CGO_ENABLED=0 GOOS=linux GOARCH=arm64 \
    go build -buildvcs=false -tags lambda.norpc -trimpath -ldflags='-s -w' \
    -o "build/$fn/bootstrap" "./cmd/$fn"
  (cd "build/$fn" && zip -q -j "../$fn.zip" bootstrap)
done
