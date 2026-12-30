# the security policy stops run as it stops apply
set -e
! "$BIN" run "$HOST" -m command -a "echo onigirazu-e2e-forbidden" -i "$INVENTORY" --security-policy policy.json >out 2>&1
grep -q "blocked pattern" out
! "$BIN" run "$HOST" -m file -a "path=/tmp/x state=touch" -i "$INVENTORY" --security-policy policy.json >out 2>&1
grep -q "not in allowed modules" out
"$BIN" run "$HOST" -m command -a "true" -i "$INVENTORY" --security-policy policy.json >/dev/null 2>&1

# blocked directories hold for every module that writes, quotes hide no command
paths() { "$BIN" "$@" -i "$INVENTORY" --security-policy paths-policy.json >out 2>&1; }
refused() { if paths "$@"; then echo "not refused: $*"; exit 1; fi; grep -q "security validation failed" out; }
D=/tmp/onigirazu-e2e-policy
"$BIN" run "$HOST" -m shell -a "rm -rf $D $D-open; mkdir -p $D/no $D-open && echo kept >$D/no/f" -i "$INVENTORY" >/dev/null 2>&1
refused run "$HOST" -m lineinfile -a "path=$D/no/f line=added"
refused run "$HOST" -m replace -a "path=$D/no/f regexp=kept replace=gone"
refused run "$HOST" -m lineinfile -a "path=../..$D/no/f line=added"
refused run "$HOST" -m copy -a "src=f dest=$D-open/"
refused run "$HOST" -m command -a "r\\m -rf $D/no"
refused apply blocked.yml --limit "$HOST" --state "$PWD/blocked.state"
rm -f blocked.state*
paths run "$HOST" -m lineinfile -a "path=$D-open/g line=added create=true"
"$BIN" run "$HOST" -m shell -a "test \"\$(cat $D/no/f)\" = kept && test \"\$(cat $D-open/g)\" = added && rm -r $D $D-open" \
  -i "$INVENTORY" >/dev/null 2>&1
