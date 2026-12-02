#!/usr/bin/env bash
# Usage: resolve-spec-ref.sh <ref> [app|platform]
# Accepts an app release tag or a full Platform commit SHA.
set -euo pipefail
ref=${1:-}
case ${2:-app} in
  app)
    if [[ ! "$ref" =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]]; then
      echo "refusing to sync from '$ref': not an app release tag" >&2
      exit 2
    fi
    ;;
  platform)
    if [[ ! "$ref" =~ ^[0-9a-f]{40}$ ]]; then
      echo "refusing Platform spec sync without a full commit SHA" >&2
      exit 2
    fi
    ;;
  *)
    echo "unknown spec source" >&2
    exit 2
    ;;
esac
echo "$ref"
