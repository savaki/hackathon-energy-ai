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
# "why this matters" line, which is why gate 1 below treats their absence as a
# failed fetch rather than letting the run quietly publish a thinner site.
aws s3 sync "${b}/crawler-input/adjudications" "${app}/pipeline/out" --only-show-errors

# GATE 1 — never rebuild from an incomplete fetch. A partial sync does not fail
# the commands above (missing objects are not an error), so verify the tree is
# actually complete before anything downstream can overwrite live data.
echo "== gate 1: inputs complete"
python3 "${app}/pipeline/guard.py" inputs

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

# GATE 2 — compare what we just built against what is already live. A payload
# that lost most of its records means a source went dark or a build degraded;
# publishing it would replace a good site with the hole. Stale beats wrong.
echo "== gate 2: rebuilt payloads sane vs live"
prev="${app}/live-prev"
mkdir -p "${prev}/data"
aws s3 cp "${b}/site/page-data.json" "${prev}/page-data.json" --only-show-errors || true
aws s3 cp "${b}/site/origination-data.json" "${prev}/origination-data.json" --only-show-errors || true
aws s3 cp "${b}/site/data/meet.json" "${prev}/data/meet.json" --only-show-errors || true
python3 "${app}/pipeline/guard.py" payloads "${prev}"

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
