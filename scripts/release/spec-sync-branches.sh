#!/usr/bin/env bash
# Usage: spec-sync-branches.sh [app|platform]
# Prints the target branches as JSON. App syncs also serve release-0.x when
# that branch exists and v1.0.0 has not been tagged.
set -euo pipefail
if [[ "${1:-app}" == platform ]]; then
  echo '["main"]'
  exit 0
fi
here=$(cd "$(dirname "$0")" && pwd)
git=${GIT_BIN:-git}
exists=$("$here/tag-exists.sh" v1.0.0)
if [[ "$exists" == yes ]]; then
  echo '["main"]'
  exit 0
fi
# Only git's exit code 2 (no matching ref) means absent; any other failure stops the plan.
code=0
"$git" ls-remote --exit-code --heads origin refs/heads/release-0.x >/dev/null || code=$?
case $code in
  0) echo '["main","release-0.x"]' ;;
  2) echo '["main"]' ;;
  *)
    echo "could not look up release-0.x on origin" >&2
    exit 1
    ;;
esac
