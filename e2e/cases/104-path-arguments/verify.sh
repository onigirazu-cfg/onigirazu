set -e
cd /home/onigirazu-e2e-path
test "$(cat app/copy)" = copied
test "$(cat app/line)" = added
test "$(readlink app/link)" = /home/onigirazu-e2e-path/app/copy
test "$(cat app/one app/two | tr '\n' ' ')" = "one two "
test "$(stat -c %U:%a app)" = onigirazu-e2e-path:750
test ! -e skipped
test ! -e /tmp/onigirazu-e2e-injected
test ! -e '/home/e2e/~'
