#!/usr/bin/env bash
#
# End-to-end proof that the local pipeline works with no network access.
#
# It stages two real ERCOT GIS workbooks into a drop directory — exactly what a
# human downloading one spreadsheet a month produces — then runs the same
# seed/run cycle that EventBridge and Lambda run in AWS, and asserts that
# records land on disk under the key layout in docs/ARCHITECTURE.md.
#
# Nothing here touches a network. ERCOT's default ingest mode is the drop
# directory, so the fetch leg reads a local file; discovery, parsing, the diff
# engine and record emission are the same code the deployed worker runs.
#
# Usage:
#   scripts/e2e.sh              # run in ./.e2e, wiping it first
#   E2E_DIR=/tmp/x scripts/e2e.sh
#   E2E_KEEP=1 scripts/e2e.sh   # keep the workspace to poke at afterwards
set -euo pipefail

repo_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$repo_root"

E2E_DIR="${E2E_DIR:-$repo_root/.e2e}"
E2E_KEEP="${E2E_KEEP:-0}"

fixtures="$repo_root/internal/sources/ercot/testdata"
bin="$E2E_DIR/crawlctl"
data_dir="$E2E_DIR/data"
drop_dir="$E2E_DIR/drop/ercot"

step() { printf '\n\033[1m== %s\033[0m\n' "$*"; }
ok()   { printf '   \033[32mok\033[0m   %s\n' "$*"; }
fail() { printf '   \033[31mFAIL\033[0m %s\n' "$*" >&2; exit 1; }

step "Preparing workspace $E2E_DIR"
rm -rf "$E2E_DIR"
mkdir -p "$drop_dir" "$data_dir" "$E2E_DIR/var"
ok "clean workspace"

step "Building crawlctl"
CGO_ENABLED=0 go build -o "$bin" ./cmd/crawlctl
ok "built $bin"

step "Staging the ERCOT drop directory"
# The filenames matter. The report month is parsed out of the FriendlyName
# embedded in the name, and the publish date is derived deterministically from
# it — never from the file's modification time, so a re-copied file does not
# land under a second key and get ingested twice.
cp "$fixtures/gis_edition_2026_06.xlsx" "$drop_dir/GIS_Report_Jun2026.xlsx"
cp "$fixtures/gis_edition_2026_07.xlsx" "$drop_dir/GIS_Report_July2026.xlsx"
ok "two adjacent editions staged (2026-06, 2026-07)"

flags=(
  --data-dir="$data_dir"
  --queue-dir="$E2E_DIR/var/queue"
  --state-db="$E2E_DIR/var/state.db"
  --drop-dir="$drop_dir"
  --log-level=warn
)
crawlctl() { "$bin" "${flags[@]}" "$@"; }

step "crawlctl sources"
crawlctl sources

step "crawlctl seed --source=ercot.gis"
crawlctl seed --source=ercot.gis

step "crawlctl run --source=ercot.gis --workers=2"
crawlctl --json run --source=ercot.gis --workers=2 >"$E2E_DIR/run.json"
crawlctl --json ls --prefix=records/ >"$E2E_DIR/ls.json"

diff_key="$(python3 -c '
import json, sys
keys = json.load(open(sys.argv[1]))["keys"]
print(next((k for k in keys if "/gis_change/" in k), ""))' "$E2E_DIR/ls.json")"
if [ -z "$diff_key" ]; then
  fail "no month-over-month diff part was written; the two-edition diff did not run"
fi
crawlctl --json inspect --key="$diff_key" --limit=1 >"$E2E_DIR/diff.json"

step "Replaying seed and run (must be idempotent)"
crawlctl seed --source=ercot.gis >/dev/null
crawlctl --json run --source=ercot.gis --workers=2 >/dev/null
crawlctl --json ls --prefix=records/ >"$E2E_DIR/ls2.json"
crawlctl --json stats >"$E2E_DIR/stats.json"
ok "replay complete"

step "Robots-restricted sources are excluded unless asked for"
if crawlctl seed --source=tceq.nsr --dry-run >/dev/null 2>"$E2E_DIR/skip.txt"; then
  fail "tceq.nsr was seeded without --include-restricted"
fi
grep -q -- '--include-restricted' "$E2E_DIR/skip.txt" ||
  fail "the skip message did not say how to include the source"
grep -q 'tceq.nsr' "$E2E_DIR/skip.txt" ||
  fail "the skip did not name the source; a silent skip is indistinguishable from an empty queue"
ok "tceq.nsr was skipped, loudly, with the remedy named"

step "The S3 migration command"
crawlctl sync --bucket=energy-crawler-prod --dry-run

step "Verifying"
python3 "$repo_root/scripts/e2e_verify.py" "$E2E_DIR"

step "Summary"
crawlctl stats

printf '\n\033[32mE2E PASSED\033[0m — offline, no network, real records under %s\n' "$data_dir/records"
if [ "$E2E_KEEP" = "1" ]; then
  printf 'Workspace kept at %s\n' "$E2E_DIR"
else
  printf 'Set E2E_KEEP=1 to keep %s for inspection.\n' "$E2E_DIR"
fi
