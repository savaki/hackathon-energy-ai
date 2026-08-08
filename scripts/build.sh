#!/usr/bin/env bash
set -euo pipefail

# Canonical build entry point. Keeping orchestration in Bash means local and
# CI builds do not depend on make or platform-specific developer tools.
root="$(cd "$(dirname "$0")/.." && pwd)"

"$root/scripts/build-web.sh"
"$root/scripts/build-lambda.sh"
