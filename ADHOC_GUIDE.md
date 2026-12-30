# Ad-hoc Commands

`onigirazu run` runs one module on a set of hosts without a playbook.

```bash
onigirazu run <host-pattern> [command] -i <inventory> [flags]
```

An inventory is required: `-i` (repeatable, also a host list such as `web1,web2`) or
`$ANSIBLE_INVENTORY`. The host pattern is `all`, a group or a host name. The exit code is 1
when any host failed.

## Ways to give the command

| Form | Example | Runs |
|------|---------|------|
| `-m` with `key=value` args | `run all -m package name=nginx state=present` | the named module |
| plain command (default) | `run all "uptime"` | `command` module |
| natural language | `run web "install nginx package"` | `package`, `service` or `file` |
| `module:key=value,…` | `run all "service:name=nginx,state=started"` | the named module |
| JSON | `run all '{"module":"file","args":{"path":"/tmp/x","state":"touch"}}'` | the named module |
| YAML | `run all $'module: file\nargs:\n  path: /tmp/x\n  state: touch'` | the named module |

Without `-m` the string is tried in this order: JSON (starts with `{`), YAML (contains
`module:` or `args:`), `module:args` (contains `:` and no space), natural language, and
otherwise a plain command.

### -m and arguments

```bash
onigirazu run all -m ping -i inventory.yml
onigirazu run web -m service name=nginx state=restarted -i inventory.yml
onigirazu run all -m shell cmd="df -h | grep /dev" -i inventory.yml
onigirazu run all -m file path=/tmp/test mode=0644 state=touch -i inventory.yml
```

Each argument after the pattern is one `key=value` (quote values with spaces:
`msg="hello world"`). `-a` works as in Ansible: `-a "name=nginx state=present"`, or the
command of `command`, `shell`, `raw` and `script`: `-m shell -a "df -h | head chdir=/tmp"`.

### Plain commands

A string that matches no other form runs through the `command` module: it is split into
words and no shell syntax is interpreted. For pipes, redirection or `&&` use
`-m shell cmd="…"`.

### Natural language

The words are lower-cased (so are paths). Recognised forms:

| Words | Result |
|-------|--------|
| `install\|add NAME package` | `package name=NAME state=present` |
| `remove\|uninstall\|delete NAME package` | `package name=NAME state=absent` |
| `update\|upgrade NAME package` | `package name=NAME state=latest` |
| `start\|stop\|restart\|reload NAME service` | `service name=NAME state=started\|stopped\|restarted\|reloaded` |
| `create\|touch file PATH` | `file path=PATH state=touch` |
| `delete file PATH` | `file path=PATH state=absent` |

Anything else (for example `remove file /tmp/x` or `install the mysql package`) is run as
a plain command. Prefer `-m` when in doubt.

### module:args

`package:name=nginx,state=present`. No spaces are allowed; a value with a space makes the
string a plain command.

## Output

`-o text` (default), `json`, `yaml` or `table`.

```json
{
  "total": 1, "success": 1, "failed": 0, "changed": 1, "skipped": 0,
  "duration": "10.5ms",
  "results": [
    {"host": "web1", "status": "success", "changed": true, "message": "root", "duration": "10.2ms"}
  ]
}
```

`status` is `success`, `failed` or `skipped`; `message` is the command's stdout, or the
module's `msg`; failed hosts carry `error`. YAML has the same fields.

Log lines go to stderr, so stdout parses as is:

```bash
onigirazu run all -m ping -i inventory.yml -o json | jq -r '.results[] | select(.status=="success") | .host'
```

## Flags

| Flag | Meaning |
|------|---------|
| `-m, --module` | module name |
| `-a, --args` | module arguments, as in Ansible (repeatable) |
| `-f, --parallel N` | hosts in parallel, default 10 (0 or less means 5) |
| `-o, --output` | `text`, `json`, `yaml`, `table` |
| `-u, --user` | SSH user for all hosts |
| `-k, --key-file` | SSH private key for all hosts |
| `-b, --become`, `--become-user` | run the module with sudo (as root, or the given user) |
| `-e, --extra-vars` | variables: `key=value ...`, JSON/YAML, or `@file`; usable in `{{ }}` in the arguments. Connection variables such as `ansible_user` win over the inventory and the flags |
| `--check`, `--diff`, `--timeout` | check mode (modules without it are skipped), file diffs, per-host timeout |
| `-V, --verbose-mode` | detailed results |
| `--lenient` | skip invalid inventory entries |
| `--no-color` | plain output |

The security policy (`--security-policy`, see [SECURITY_POLICY_GUIDE.md](SECURITY_POLICY_GUIDE.md))
applies to `run` as to `apply`.

## Compared with Ansible

| Ansible | Onigirazu |
|---------|-----------|
| `ansible all -i inv -m ping` | `onigirazu run all -i inv -m ping` |
| `ansible all -i inv -a "uptime"` | `onigirazu run all -i inv "uptime"` |
| `ansible all -i inv -m shell -a "df -h \| head"` | `onigirazu run all -i inv -m shell -a "df -h \| head"` |
| `ansible all -i web1,web2 -m ping` | `onigirazu run all -i web1,web2 -m ping` |
| `ansible all -i inv -m package -a "name=nginx state=present" -b` | `onigirazu run all -i inv -m package -a "name=nginx state=present" -b` |

