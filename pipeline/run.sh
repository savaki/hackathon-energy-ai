#!/usr/bin/env bash
# Scheduled pipeline run: S3 inputs -> build_graph/build_deeplinks/
# build_pagedata/build_meet -> S3 site payloads. Runs in the Docker image
# built from pipeline/Dockerfile; locally: DATA_BUCKET=... pipeline/run.sh
set -euo pipefail

: "${DATA_BUCKET:?DATA_BUCKET is required (e.g. dev-hackathon-energy-ai--data)}"
export AWS_REGION="${AWS_REGION:-us-west-2}"

app="$(cd "$(dirname "$0")/.." && pwd)"
b="s3://${DATA_BUCKET}"

echo "== sync inputs from ${b}/crawler-input/"
aws s3 sync "${b}/crawler-input/crawler" "${app}/tmp/energy-hackathon/crawler" --only-show-errors
aws s3 sync "${b}/crawler-input/extract" "${app}/tmp/energy-hackathon/extract" --only-show-errors
mkdir -p "${app}/pipeline/out" "${app}/web/public/data"
# LLM adjudications are produced offline and are NOT regenerated here: merge
# verdicts and alias pairs feed build_graph, reasons.json feeds build_pagedata.
# build_pagedata tolerates a missing reasons.json by silently dropping every
# "why this matters" line, so losing this sync degrades the site without failing.
aws s3 sync "${b}/crawler-input/adjudications" "${app}/pipeline/out" --only-show-errors
for required in reasons.json alias_pairs.json; do
  [ -s "${app}/pipeline/out/${required}" ] ||
    echo "WARNING: ${required} missing from crawler-input/adjudications — LLM-derived copy will be absent" >&2
done

echo "== build"
cd "${app}/pipeline"
# The core chain is order-dependent: the graph feeds deeplinks, which feed
# page-data, which every downstream builder reads. A failure here is fatal.
core=(build_graph.py build_deeplinks.py build_pagedata.py)
for step in "${core[@]}"; do python3 "$step"; done

# Downstream builders are independent of each other and discovered by glob, so
# a teammate adding build_*.py needs no change here. Each is best-effort: one
# half-finished script must not stop the payloads that did build from shipping.
for step in build_*.py; do
  case " ${core[*]} " in *" ${step} "*) continue ;; esac
  python3 "$step" || echo "WARNING: ${step} failed — its payload will be stale" >&2
done

echo "== publish site payloads to ${b}/site/"
# Sync rather than an enumerated list so newly added payloads publish on their
# own. --size-only would miss same-size rewrites, so leave timestamp compare on.
aws s3 cp "${app}/web/public/page-data.json" "${b}/site/page-data.json" \
  --only-show-errors --content-type application/json --cache-control "public, max-age=60"
aws s3 cp "${app}/web/public/origination-data.json" "${b}/site/origination-data.json" \
  --only-show-errors --content-type application/json --cache-control "public, max-age=60"
aws s3 sync "${app}/web/public/data" "${b}/site/data" --only-show-errors \
  --content-type application/json --cache-control "public, max-age=60"

echo "== archive pipeline/out for debugging"
aws s3 sync "${app}/pipeline/out" "${b}/pipeline-out/" --only-show-errors

echo "pipeline run complete: $(date -u +%FT%TZ)"
