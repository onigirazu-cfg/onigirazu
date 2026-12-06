#!/usr/bin/env bash
set -euo pipefail

fail() {
  echo "Gate verification failed: $1" >&2
  exit 1
}

[[ $# -eq 3 ]] || fail 'usage: verify-gate-run.sh <run_id> <repo> <expected_sha>'
run_id=$1
repo=$2
expected_sha=$3
[[ "$run_id" =~ ^[0-9]+$ ]] || fail 'run id must be numeric'

if ! run=$(gh api "repos/$repo/actions/runs/$run_id" 2>/dev/null); then
  fail 'could not fetch gate run'
fi
if ! path=$(jq -er '.path | strings' <<< "$run" 2>/dev/null); then
  fail 'could not parse workflow path'
fi
[[ "$path" == *release-gate.yml ]] || fail 'workflow path is not release-gate.yml'
if ! head_sha=$(jq -er '.head_sha | strings' <<< "$run" 2>/dev/null); then
  fail 'could not parse gate commit SHA'
fi
[[ "$head_sha" == "$expected_sha" ]] || fail 'gate commit SHA does not match tag commit'

# The run is still in progress while it dispatches Release; verify the job.
if ! jobs=$(gh api "repos/$repo/actions/runs/$run_id/jobs" --paginate 2>/dev/null); then
  fail 'could not fetch gate jobs'
fi
if ! conclusions=$(jq -cer -s '[.[].jobs[] | select(.name == "Quality Gate") | .conclusion]' <<< "$jobs" 2>/dev/null); then
  fail 'could not parse gate jobs'
fi
[[ "$conclusions" != '[]' ]] || fail 'Quality Gate job is missing'
if ! jq -e 'all(.[]; . == "success")' <<< "$conclusions" >/dev/null 2>&1; then
  fail 'Quality Gate job did not succeed'
fi
