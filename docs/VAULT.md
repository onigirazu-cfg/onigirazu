# Ansible Vault

Onigirazu reads Ansible Vault data (format 1.1 and 1.2, AES256) and writes it in the same
format, so files work with both tools.

## What is decrypted

- Whole encrypted files: playbooks, `vars_files`, `include_vars`, inventories,
  `group_vars`/`host_vars`, role `defaults`/`vars`/tasks, `-e @file`
- `!vault |` values inside any of these files
- `copy` and `template` source files (`decrypt: false` on `copy` copies them as they are)
- SOPS-encrypted YAML/JSON files are opened the same way, through the `sops` binary (not `copy`/`template` sources): see [Secrets — SOPS](BITWARDEN_INTEGRATION.md#sops)

## Passwords

```bash
onigirazu apply site.yml -i hosts.ini --vault-password-file ~/.vault_pass
onigirazu apply site.yml -i hosts.ini --ask-vault-pass            # or -J
onigirazu apply site.yml -i hosts.ini --vault-id prod@~/.vault_prod --vault-id dev@prompt
```

Sources, all combined as in Ansible: `--vault-id label@file|prompt`, `--vault-password-file`,
`--ask-vault-pass`, `ANSIBLE_VAULT_IDENTITY_LIST`, `ANSIBLE_VAULT_PASSWORD_FILE`, and
`vault_identity_list` / `vault_password_file` in the `[defaults]` of `ansible.cfg`
(`ANSIBLE_CONFIG`, `./ansible.cfg`, `~/.ansible.cfg`, `/etc/ansible/ansible.cfg`).

A password file is read as text (trailing newline removed); an executable one is run and its
output is the password. Passwords are asked for only when encrypted data is met. Data encrypted
with a vault id (format 1.2) tries the password with that label first.

## The vault command

```bash
onigirazu vault encrypt group_vars/prod/secrets.yml --vault-password-file ~/.vault_pass
onigirazu vault decrypt secrets.yml
onigirazu vault view secrets.yml
onigirazu vault encrypt_string --name db_password 's3cret'     # prints a !vault value
```

Encryption uses the first password given (`--vault-id prod@file` writes format 1.2 with the
label); without one it asks twice.

## Secret masking

Onigirazu registers decrypted `!vault` scalars individually. A whole encrypted
file is loaded as ordinary data, so its values are not automatically registered.
Values shorter than four bytes are not registered. In a multi-line value each line
of 16 bytes or more is also masked on its own; shorter lines are not once output is
split into lines. A value is also masked as JSON, quoted YAML and Python's repr (a dict in `debug`)
write it; other transformations, such as `b64encode`, are not recognized. Use `no_log: true` on tasks that could expose such values.

Registered values are masked in error messages, logs, apply and diff output and the execution cache,
plan, drift, verify and comply reports, notifications, serve job results and
progress, MCP tool replies, audit records and the interactive dashboard. In the
execution state file, task errors and output are masked. Play and task names, keys and
resource identities are retained for matching and tracking, so avoid putting
secrets in those fields. `onigirazu inventory` prints real values, as
`ansible-inventory` does, because other tools read them.

Managed state and rollback snapshots retain original values so undo can restore
resources. Their local files use mode 0600 on Unix. The execution cache uses
mode 0700 for its directory and 0600 for result files. Masking applies to newly
written records.
