# apply records what the playbook manages; with tasks removed, plan lists
# them and apply removes the created ones and puts the adopted file back
set -e
"$BIN" state resources playbook.yml > res
grep -E "^$HOST +file +/tmp/e2e-ms/created +created" res
grep -E "^$HOST +file +/tmp/e2e-ms/existing +adopted" res
grep -E "^$HOST +user +e2ems +created" res
cp playbook.yml v1.yml
trap 'cp v1.yml playbook.yml' EXIT
# a file task that did not run (when: false) could manage any file on the
# host: plan keeps them and says why
cp v2.yml playbook.yml
"$BIN" plan playbook.yml -i "$INVENTORY" > out 2>&1
grep -F "kept: file /tmp/e2e-ms/created on $HOST, a task that could manage it did not complete" out
if grep -F -- "- file /tmp/e2e-ms/created on $HOST: remove" out; then exit 1; fi
# a run with --limit does not see every host: it lists and removes nothing
cp v3.yml playbook.yml
"$BIN" apply playbook.yml -i "$INVENTORY" --limit "$HOST" > out 2>&1
if grep -E "/tmp/e2e-ms/(created|existing) on|e2ems on" out; then exit 1; fi
"$BIN" state resources playbook.yml | grep -E "^$HOST +file +/tmp/e2e-ms/created +created +created file"
# a full run cleans up what left the playbook
"$BIN" plan playbook.yml -i "$INVENTORY" > out 2>&1
grep -F -- "- file /tmp/e2e-ms/created on $HOST: remove" out
grep -F -- "< file /tmp/e2e-ms/existing on $HOST: put back" out
grep -F -- "- user e2ems on $HOST: remove" out
! grep -F "/tmp/e2e-ms/kept on" out
# plan leaves the state alone
"$BIN" state resources playbook.yml | grep -E "^$HOST +file +/tmp/e2e-ms/created +created +created file"

# a lock left by a dead run stops apply until state unlock
printf '{"id":"deadbeef","who":"e2e@ci","pid":1,"operation":"apply","created":"2026-01-01T00:00:00Z"}' > .onigirazu/playbook.state.json.lock
! "$BIN" apply playbook.yml -i "$INVENTORY" --limit "$HOST" > out 2>&1
grep -F "lock ID deadbeef" out
"$BIN" state unlock playbook.yml deadbeef

"$BIN" apply playbook.yml -i "$INVENTORY" --no-destroy > out 2>&1
"$BIN" state resources playbook.yml | grep -E "^$HOST +file +/tmp/e2e-ms/created .*orphan: destroy"

"$BIN" apply playbook.yml -i "$INVENTORY" > out 2>&1
grep -F "removed file /tmp/e2e-ms/created on $HOST" out
grep -F "put back file /tmp/e2e-ms/existing on $HOST" out
grep -F "removed user e2ems on $HOST" out
! "$BIN" state resources playbook.yml | grep -E "^$HOST +(file +/tmp/e2e-ms/created|user)"
"$BIN" apply check.yml -i "$INVENTORY" --limit "$HOST" > out 2>&1

# back to the first playbook for the idempotency run
# (every host: the cleanup above ran on all of them)
cp v1.yml playbook.yml
"$BIN" apply playbook.yml -i "$INVENTORY" > out 2>&1
