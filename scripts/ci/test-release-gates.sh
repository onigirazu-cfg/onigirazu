#!/usr/bin/env bash
set -euo pipefail

script_dir=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
work_dir=$(mktemp -d)
trap 'rm -rf "$work_dir"' EXIT
mkdir "$work_dir/bin"
command -v jq >/dev/null

cat > "$work_dir/bin/gh" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
[[ "$1" == api ]] || exit 2
case "$2" in
  repos/example/repo/actions/runs/123/jobs)
    [[ "$3" == --paginate ]] || exit 2
    [[ "${GH_FAILURE:-}" != jobs ]] || exit 17
    printf '%s\n' "$GH_JOBS"
    ;;
  repos/example/repo/actions/runs/123)
    [[ "${GH_FAILURE:-}" != run ]] || exit 17
    printf '%s\n' "$GH_RUN"
    ;;
  *) exit 2 ;;
esac
EOF

cat > "$work_dir/bin/go" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
[[ "$1" == tool && "$2" == cover && "$3" == -func=* ]] || exit 2
[[ "${GO_FAILURE:-}" != yes ]] || exit 17
cat "${3#-func=}"
EOF
chmod +x "$work_dir/bin/gh" "$work_dir/bin/go"
export PATH="$work_dir/bin:$PATH"
export GH_TOKEN=offline-test
export GITHUB_OUTPUT="$work_dir/outputs"
unset COVERAGE_THRESHOLD

passed=0
failed=0
check() {
  local name=$1 expected=$2 actual=0
  shift 2
  "$@" > "$work_dir/output" 2>&1 || actual=$?
  if [[ "$actual" -eq "$expected" ]]; then
    echo "PASS: $name"
    passed=$((passed + 1))
  else
    echo "FAIL: $name (expected exit $expected, got $actual)"
    cat "$work_dir/output"
    failed=$((failed + 1))
  fi
}

export GH_RUN='{"path":".github/workflows/release-gate.yml","head_sha":"abc123","conclusion":null}'
export GH_JOBS='{"jobs":[{"name":"Tests","conclusion":"success"}]}
{"jobs":[{"name":"Quality Gate","conclusion":"success"}]}'
export GH_FAILURE=''
verify=(bash "$script_dir/verify-gate-run.sh" 123 example/repo abc123)
check 'right workflow, SHA and successful Quality Gate on a later page; run in progress' 0 "${verify[@]}"

export GH_JOBS='{"jobs":[{"name":"Quality Gate","conclusion":"failure"}]}'
check 'Quality Gate failure' 1 "${verify[@]}"
export GH_JOBS='{"jobs":[{"name":"Quality Gate","conclusion":null}]}'
check 'Quality Gate still running' 1 "${verify[@]}"
export GH_JOBS='{"jobs":[{"name":"Tests","conclusion":"success"}]}'
check 'Quality Gate missing' 1 "${verify[@]}"
export GH_JOBS='{"jobs":[{"name":"Quality Gate","conclusion":"success"}]}'
check 'wrong SHA' 1 bash "$script_dir/verify-gate-run.sh" 123 example/repo different
export GH_RUN='{"path":".github/workflows/ci.yml","head_sha":"abc123"}'
check 'wrong workflow path' 1 "${verify[@]}"
export GH_RUN='{"path":".github/workflows/release-gate.yml","head_sha":"abc123"}'
export GH_FAILURE=run
check 'gh run request fails' 1 "${verify[@]}"
export GH_FAILURE=jobs
check 'gh jobs request fails' 1 "${verify[@]}"
export GH_FAILURE=''
export GH_RUN='invalid JSON'
check 'unparsable run JSON' 1 "${verify[@]}"
export GH_RUN='{"path":".github/workflows/release-gate.yml","head_sha":"abc123"}'
export GH_JOBS='invalid JSON'
check 'unparsable jobs JSON' 1 "${verify[@]}"

# The go stub reads these fixtures as go tool cover output, with no Go build.
coverage=(bash "$script_dir/check-coverage.sh" "$work_dir/coverage.out")
printf 'total: (statements) 44.9%%\n' > "$work_dir/coverage.out"
check 'coverage below threshold' 1 "${coverage[@]}"
printf 'total: (statements) 45.0%%\n' > "$work_dir/coverage.out"
check 'coverage at threshold' 0 "${coverage[@]}"
printf 'total: (statements) 60.0%%\n' > "$work_dir/coverage.out"
check 'coverage above threshold' 0 "${coverage[@]}"
check 'test-only threshold override' 1 env COVERAGE_THRESHOLD=61 "${coverage[@]}"
printf 'total: (statements) unknown%%\n' > "$work_dir/coverage.out"
check 'unparsable coverage total' 1 "${coverage[@]}"
printf 'example.go:1: Example 60.0%%\n' > "$work_dir/coverage.out"
check 'missing coverage total' 1 "${coverage[@]}"
export GO_FAILURE=yes
check 'go tool cover fails' 1 "${coverage[@]}"

echo "$passed passed, $failed failed"
[[ "$failed" -eq 0 ]]
