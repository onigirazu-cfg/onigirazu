# Compatibility check against Ansible

`compat/run.sh` runs each playbook in `cases/` with `ansible-playbook` and with onigirazu, each on its
own fresh container from the rig image, twice (the second run shows idempotence), and compares:

- per task: status (`ok`, `changed`, `skipped`, `failed`, `ignored`) and message (debug output, the
  `fail` module's message; other error texts differ between the tools and are not compared);
- the files the playbook left under `/root/compat` (checksums).

Loop items, which onigirazu reports one by one, are folded into one task first.

```bash
make docker-up RIG=ubuntu2404       # the rig image and key
compat/run.sh                       # all cases
compat/run.sh compat/cases/loops.yml
```

Workflow `Ansible comparison` runs it for pull requests that touch the code, on the docker-test-lab
runner (label `compat`).

A case that starts with `# compat-hosts: N` runs on N hosts (`h1`..`hN`, in groups `odd` and `even`); each host's
tasks and files are compared on their own, since hosts run in parallel.

Needs docker, `ansible-playbook` (ansible-core, e.g. `uv tool install ansible-core`) and go. Runs on
the docker-test-lab VM. A case is a plain Ansible playbook for `hosts: all`; write results under
`/root/compat` or print them with `debug`.

## Inventories

`compat/inventory/run.sh [count] [seed]` makes random INI and YAML inventories of one to three files, reads
them with ansible-core and with onigirazu, and compares group membership, matches for six host patterns,
connection settings and host variables. It needs only ansible-core and go. The workflow runs it with a fixed seed.
Without a seed it takes a random one and prints it. Differences that are on purpose (`docs/INVENTORY_FORMATS.md`) are not generated.

```bash
compat/inventory/run.sh 5000        # look for new differences
compat/inventory/run.sh 1500 1      # the run of the workflow
```

## Known differences

- A glob or regex in `hosts:` or `--limit` does not match the group `all` by its name: `a*` selects names that
  start with `a`, in Ansible every host.
- A name that is both a group and a host selects the group. Ansible takes the host.
- `web*[1]`, a subscript after a glob, counts the matching hosts once each in inventory order. Ansible counts the
  hosts of matching groups first and can count a host twice.
- The order of hosts: onigirazu runs the hosts of every group in the order in which the inventory first lists
  them, Ansible in the order of each group. It shows in `serial` batches and in the host of `run_once`.
- A `when:` that is not a boolean (`when: some_string`): ansible-core 2.19+ fails the task,
  onigirazu treats it as truthy/falsy.
- A debug `msg` that is a whole boolean expression: Ansible keeps the boolean (`true`), onigirazu
  prints text (`True`); compared as equal.
- Whole numbers beyond 64 bits (`2 ** 64`): Ansible prints every digit, onigirazu an approximate
  float (`1.8446744073709552e+19`), and a result too large for a float fails.
- Dict keys are text: `{1: 'a', '1': 'b'}` has one entry (two in Ansible), and a null key fails.
- `to_json` preserves dict order within an expression. Dicts from YAML variables, facts and
  stored `set_fact` results have no recorded order, so their keys print sorted even with `sort_keys=false`.
- `to_yaml` uses block style for nested mappings where Ansible can use flow style such as `{z: 1, b: 2}`.
- Playbook `{{ }}` strings keep backslashes as in Ansible. In template files, bare expressions and
  `{% %}` statements, Python escapes are decoded except named Unicode escapes such as `\N{BULLET}`,
  which stay as written.
- Presentation, normalized away: Ansible prefixes role tasks with `role : ` and reports
  include_tasks/include_role as tasks of their own.
- A loop over `include_tasks` runs each included task over the items in turn (Ansible runs the whole
  file per item).
- An `include_tasks` whose `when` is false: Ansible reports the include as skipped, onigirazu each
  included task (includes are expanded before the run).
- A template that renders to a Python literal, such as `content: "{{ port }}\n"`, becomes that value
  in Ansible (the number 80, written as `80` without the newline); onigirazu keeps the text.
- `file: state=touch` on an existing file: Ansible reports changed every run (times move); onigirazu
  reports ok, so a second run and drift checks stay clean. The case uses `preserve` for both times.
- `blockinfile` accepts markers with a CRLF ending, or an `END` marker on a last line without a newline;
  Ansible does not see them and adds a second block. Without a block to remove, onigirazu leaves a file
  that does not end in a newline alone; Ansible adds the newline and reports changed.
- `lineinfile` with a newline at the end of `line` (`line: |`): onigirazu finds the line on the next run;
  Ansible never does and adds it every time. With `firstmatch` and `insertafter`, Ansible adds the line
  after the match even if it stands further down; onigirazu leaves the file as it is.

## Real roles on real VMs

The container corpus does not catch everything: a pilot of the ClanRed `clanred.infra` roles on two
disposable e2e VMs (2026-10-09) found handlers lost after `meta: flush_handlers` inside a role, no retry
of a refused SSH connection after a task restarted sshd, `find` ignoring `age`, `validate` ignored and
unknown module arguments ignored (all fixed since; unknown arguments now fail as in Ansible). The method, per role, on the kept VMs of an e2e run
(`keep_vms`): the role's molecule `converge.yml` with onigirazu twice (the second run must change
nothing), its `verify.yml`, then `ansible-playbook` with the same `converge.yml` on the same hosts: every
task Ansible still changes is something onigirazu left different, or a task that is not idempotent
under Ansible either (tell the two apart by running Ansible alone on a fresh VM). Environment
differences show up as verify assertions about things the molecule image has and the VM does not (and
the other way round), not as changes.
