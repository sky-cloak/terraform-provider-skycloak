#!/usr/bin/env bash
# Run: bash scripts/release/resolve-spec-ref_test.sh
set -uo pipefail
here=$(cd "$(dirname "$0")" && pwd)
fail=0

# check NAME WANT_STDOUT WANT_EXIT REF [SOURCE]
check() {
  local name=$1 want=$2 want_code=$3
  shift 3
  local got code
  got=$("$here/resolve-spec-ref.sh" "$@" 2>/dev/null)
  code=$?
  if [[ "$got" != "$want" || $code -ne $want_code ]]; then
    echo "FAIL $name: got '$got' (exit $code), want '$want' (exit $want_code)"
    fail=1
  else
    echo "ok   $name"
  fi
}

check "a release tag is accepted" v3.5.6 0 v3.5.6
check "a multi-digit release tag is accepted" v10.17.123 0 v10.17.123
check "no ref is refused, so a run can never guess a release" "" 2 ""
check "a branch name is refused, so a sync can never pull main" "" 2 main
check "a suffixed tag is refused, since app never releases pre-releases" "" 2 v3.5.6-rc1
check "a tag buried in other text is refused" "" 2 refs/tags/v3.5.6
check "the parts must be separated by dots" "" 2 v3x5x6
check "every part needs at least one digit" "" 2 v3..6
check "a missing major is refused" "" 2 v.5.6

sha=0123456789abcdef0123456789abcdef01234567
check "a full Platform commit SHA is accepted" "$sha" 0 "$sha" platform
check "a missing Platform ref is refused" "" 2 "" platform
check "a Platform branch name is refused" "" 2 main platform
check "a qualified Platform branch ref is refused" "" 2 refs/heads/main platform
check "a Platform release tag is refused" "" 2 v3.5.6 platform
check "an abbreviated Platform SHA is refused" "" 2 "${sha:0:12}" platform
check "a non-hexadecimal Platform SHA is refused" "" 2 "${sha:0:39}g" platform
check "an app sync refuses a commit SHA" "" 2 "$sha" app
check "an unknown source is refused" "" 2 "$sha" unknown

exit $fail
