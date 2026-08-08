#!/usr/bin/env bash
set -euo pipefail

# Computes the release tag as {build number}.{first 6 of commit hash},
# packages web/dist, and publishes it as a GitHub release.
# Requires GH_TOKEN and GITHUB_RUN_NUMBER (provided by the workflow).

root="$(cd "$(dirname "$0")/.." && pwd)"

build="${GITHUB_RUN_NUMBER:?GITHUB_RUN_NUMBER is not set}"
sha="$(git -C "$root" rev-parse HEAD)"
tag="${build}.${sha:0:6}"

if gh release view "$tag" >/dev/null 2>&1; then
  echo "release $tag already exists; skipping"
  exit 0
fi

archive="$root/web-$tag.zip"
(cd "$root/web/dist" && zip -r "$archive" .)

gh release create "$tag" "$archive" --title "$tag" --target "$sha" --generate-notes
