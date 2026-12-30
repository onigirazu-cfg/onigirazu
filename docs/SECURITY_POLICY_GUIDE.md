# Security Policy

A security policy restricts what `onigirazu apply` (and `plan`, `drift`, `run`) may do. It lives on the control
machine (where you run `onigirazu`). **Without a policy file nothing is restricted.**

## Where the policy comes from

The first match wins:

1. `--security-policy <file>`
2. `$ONIGIRAZU_SECURITY_POLICY`
3. `./security-policy.json`
4. `~/.onigirazu/security-policy.json`
5. `/etc/onigirazu/security-policy.json`

An explicitly given file (1, 2) must exist. `apply` and `run` log which file was loaded.

## Format

JSON. Every key is optional; a missing key means "no restriction". Keys starting
with `_` are comments. Unknown keys are an error, so typos do not silently disable
a restriction.

| Key | Effect |
|-----|--------|
| `allowed_hosts` | Host address or inventory name must match one entry (`*` wildcards) |
| `allowed_ports` | SSH port of the host must be listed |
| `allowed_modules` | Only these modules may run |
| `allowed_directories` | Paths a task writes must be one of these directories or below it. See [Directories](#directories) |
| `blocked_directories` | Paths a task writes must not start with any of these; wins over `allowed_directories` |
| `allowed_file_types` | Extension of `copy`/`template` `dest` must be listed (e.g. `".conf"`) |
| `blocked_commands` | `shell`/`command` commands containing any of these substrings are rejected. See [Commands](#commands) |
| `max_file_size` | Maximum inline `content` size of the `file` module, bytes |
| `max_retries` | Maximum `retries` of a task |
| `max_timeout` | Maximum task timeout: `"30m"` or nanoseconds |
| `strict` | `true` adds heuristic checks, see below |

`strict: true` also rejects:

- `shell`/`command` with `;`, `$(...)`, backticks, piping into a shell, or mixed/long `&&`/`||`/`|` chains
- `rm -rf`, `dd if=`, `mkfs`, `fdisk` anywhere in a task (name or arguments)
- changes to system users/groups (`root`, `nobody`, `sudo`, …) and UID/GID 0
- `..` in paths a task writes

## Directories

The lists apply to the paths a task writes, creates, changes or deletes on the managed host:

| Module | Arguments |
|--------|-----------|
| `file`, `lineinfile`, `blockinfile`, `replace`, `ini_file`, `tempfile`, `known_hosts`, `mount` | `path` |
| `copy`, `template`, `get_url`, `git`, `subversion`, `assemble`, `unarchive` | `dest` |
| `archive` | `dest`, and `path` with `remove` |
| `config` | `path`, except for `get` and `validate` |
| `systemd` | `path` of a unit that is written or removed |
| `apt_key`, `yum_repository`, `sysctl` | `keyring`, `reposdir`, `sysctl_file` |
| `yum_repository`, `deb822_repository` | the file, when its name has a `/` |
| `pip`, `user` | `virtualenv`, `home` (unless `create_home: false`) |
| `mysql_db`, `postgresql_db` | `target` with `state: dump` |

- Aliases count too, such as `dest` of `file`. Reading (`stat`, `slurp`, `find`, `fetch`) is not restricted.
- `allowed_directories` compares whole names: `/srv` allows `/srv/app`, not `/srv-other`.
- `blocked_directories` compares the start of the path: `/etc/sudoers` also blocks `/etc/sudoers.d`, and `/etc`
  also blocks `/etc-other`. A slash at the end of an entry changes nothing.
- With either list a path must be absolute, because a relative one depends on where the host's shell starts.
- A path with `~` or `$VAR` is checked as written and again as expanded on the host. Under `allowed_directories`
  write it out in full.
- For `copy` the file name of the source is checked under `dest` as well, since `dest` may be a directory.
- `archive` with `remove` rejects a pattern that could match a blocked path, such as `/etc/*` when `/etc/shadow` is
  blocked, and names that begin with a dot and a wildcard (`/srv/.*`), which could match `..`.

Not covered: symbolic links on the host, what is inside archives and copied directories, deleting or changing a
parent of a blocked directory, paths a module uses without being told (such as `/etc/fstab`), Windows modules and
modules that run through the Ansible bridge. Restrict those with `allowed_modules`.

## Commands

A blocked text is looked for in the command as written, in the command with quotes and backslashes resolved and
repeated spaces reduced to one, and, for `command`, after `~` and `$VAR` are expanded. So `r"m"  -rf` is rejected by
`rm -rf`, but `rm -r -f` is not.

In `shell` this is best effort: the shell can build a command from variables and substitutions that the policy does
not see. Commands inside `expect`, `script`, `cron` and containers are not checked. To forbid commands reliably,
leave these modules out of `allowed_modules`.

## Example

See [examples/security-policy.json](../examples/security-policy.json).

```bash
onigirazu apply site.yml -i inventory.yml --security-policy examples/security-policy.json
```

A task that violates the policy fails with `security validation failed: …`.
