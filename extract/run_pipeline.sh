#!/usr/bin/env bash
# Extraction pipeline, in the one order that works.
#
# The ordering is not cosmetic. Extraction OVERWRITES each results/*.json, so any
# enrichment applied beforehand is silently destroyed — two independent test runs
# discovered this the hard way by stripping the geocoder's `latitude`/`longitude`
# and `geo_*` fields as "not in the schema", which was the correct call under the
# schema's own "silence is never licence to infer" rule.
#
# So: extract first, enrich second, validate last.
#
# Stage 2 (extraction) is the manual step — it is model calls, one per prompt,
# driven from prompts/*.md against samples/*.json. Everything else is scripted.

set -euo pipefail
cd "$(dirname "$0")"

echo "=== 1. sample =================================================="
${PYTHON:-python3} sample.py

cat <<'NOTE'

=== 2. extract (manual) =======================================
Run each prompts/NN-*.md against its samples/*.json and write the
result to results/NN-*.json. Not scripted: these are model calls.
Skip if results/ is already current.

NOTE

echo "=== 3. enrich =================================================="
# MUST run after extraction, never before.
${PYTHON:-python3} geocode.py
${PYTHON:-python3} infer_datacenter.py | tail -20

echo
echo "=== 4. measure ================================================="
${PYTHON:-python3} coverage.py | tail -30

echo
echo "=== 5. validate ================================================"
${PYTHON:-python3} validate.py

echo
echo "=== 6. compare against the previous round ======================"
# Defaults to results.v2; pass a different snapshot dir to diff elsewhere.
${PYTHON:-python3} compare.py "${1:-results.v2}" | tail -20
