#!/usr/bin/env bash
set -euo pipefail

# Override only in tests; workflows use the shared default.
threshold=${COVERAGE_THRESHOLD:-45}
if [[ $# -ne 1 ]]; then
  echo 'Usage: check-coverage.sh <coverage.out>' >&2
  exit 1
fi
if [[ ! "$threshold" =~ ^[0-9]+([.][0-9]+)?$ ]]; then
  echo 'Invalid coverage threshold' >&2
  exit 1
fi
if ! report=$(go tool cover -func="$1"); then
  echo 'Could not generate coverage totals' >&2
  exit 1
fi
if ! coverage=$(awk '
  $1 == "total:" && $NF ~ /^[0-9]+([.][0-9]+)?%$/ {
    value = $NF; sub(/%$/, "", value); count++
  }
  END { if (count != 1) exit 1; print value }
' <<< "$report"); then
  echo 'Could not parse total coverage' >&2
  exit 1
fi
echo "Overall coverage: ${coverage}% (threshold: ${threshold}%)"
if [[ -n "${GITHUB_OUTPUT:-}" ]]; then
  printf 'coverage=%s\nthreshold=%s\n' "$coverage" "$threshold" >> "$GITHUB_OUTPUT"
fi
if ! awk -v coverage="$coverage" -v threshold="$threshold" 'BEGIN { exit !(coverage + 0 >= threshold + 0) }'; then
  echo 'Overall coverage is below threshold' >&2
  exit 1
fi
