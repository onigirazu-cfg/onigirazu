#!/usr/bin/env bash
# Reads random inventories with ansible-core and with onigirazu and compares the
# groups, host pattern matches, connection settings and host variables.
# Needs go and the Python of ansible-core: PYTHON=..., or found by ansible-playbook.
# Usage: compat/inventory/run.sh [count] [seed]
set -euo pipefail

HERE="$(cd "$(dirname "$0")" && pwd)"
ROOT="$(dirname "$(dirname "$HERE")")"
WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT

if [ -z "${PYTHON:-}" ]; then
  tool="$(command -v ansible-playbook)" || { echo "ansible-playbook not found" >&2; exit 1; }
  PYTHON="$(sed -n '1s/^#! *//p' "$tool")"
fi
read -ra python <<< "$PYTHON" # "/usr/bin/env python3" is two words
# the settings of this machine are not part of the comparison
for name in $(compgen -e ANSIBLE_ || true); do unset "$name"; done
export ANSIBLE_CONFIG="$WORK/ansible.cfg" TMPDIR="$WORK/tmp"
mkdir "$TMPDIR"
cat > "$ANSIBLE_CONFIG" <<'CFG'
[inventory]
any_unparsed_is_failed = true
CFG
count="${1:-1000}"
seed="${2:-$RANDOM}"
echo "$count inventories, seed $seed"
"${python[@]}" "$HERE/gen.py" "$count" "$seed" > "$WORK/cases.json"
cd "$ROOT"
ONIGIRAZU_INVENTORY_CASES="$WORK/cases.json" go test -count=1 -v -run '^TestInventoryLikeAnsible$' ./internal/engine/ > "$WORK/out" 2>&1 ||
  { grep -vE '\[(INFO|WARN)\]' "$WORK/out" | head -100; exit 1; }
grep 'inventories agree' "$WORK/out"
