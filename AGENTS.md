# Onigirazu: notes for coding agents

Single Go binary that runs Ansible playbooks over SSH and WinRM, without needing Python on the hosts.
Setup, PR workflow and merge rules are in [CONTRIBUTING.md](CONTRIBUTING.md); this file holds what is easy to miss.

## Commands

```bash
make build                                    # bin/onigirazu, bin/onigirazu-test, embedded agents
go test ./internal/modules -run '^TestFileModule_Validate$' -v   # one test; zero matches also pass
go test -race -timeout=10m ./...              # all Go tests with the race detector
make lint                                     # golangci-lint v2
gofmt -s -l . && goimports -l .               # both must print nothing
make hooks                                    # pre-commit: gofmt, generated table, lint
```

## Layout

- `cmd/`: entry points. `internal/cli`: commands.
- `internal/parser`, `internal/inventory`, `internal/expression`, `internal/template`: playbooks, inventories, Jinja.
- `internal/engine`: plays and tasks. `internal/executor`, `internal/ssh`, `internal/winrm`: running on hosts.
- `internal/modules`: modules and their tests; Windows modules are `win_*.go`. `pkg/types`: shared types.
- `internal/managed`, `internal/state`, `internal/rollback`: managed state and undo.
- `e2e/cases/`: playbooks run on real VMs. `compat/`: comparison with Ansible.

The flow of a run is in [docs/architecture.md](docs/architecture.md).

## Rules

- Behavior follows the current ansible-core. Check what Ansible does, and the known differences in [compat/README.md](compat/README.md), before changing playbook semantics, module arguments or output.
- New module: follow [the module guide](docs/MODULE_DEVELOPMENT_GUIDE.md). Register it in `internal/modules/registry.go`, and add it to `checkModeModules` if it supports check mode; otherwise check mode skips it.
- Never keep an executor in a module struct: one module instance serves all hosts, so every command would go to the first host. POSIX modules use `runOnHost` or `runShellOnHost`; Windows modules go through `winClient` (see `win_system.go`).
- In check mode a module reports the change and changes nothing on the host.
- `internal/modules/module_args.go` is generated. After changing module arguments run `go generate ./internal/modules` and commit the result.
- `serve` and `listen` keep resources that left the playbook. Only a `serve` job with `destroy_orphans: true` and `approval: required` may remove them; never make removal the default.
- Secrets must not reach logs. Do not log them at all; redaction in `internal/logger` is a safety net that misses values shorter than 4 characters and changed forms of a value.
- CodeQL can treat a string literal containing "password" as sensitive data and follow it into templates and checksums. Avoid the word in new error messages and helper names in `internal/expression`.
- Update the matching page in `docs/` and `CHANGELOG.md` (`Unreleased`) in the same pull request.
- Examples and tests use `example.com` and RFC 5737 addresses, never hosts or addresses of real users.

## Releases

Merging a `feat` or `fix` commit to `main` publishes a release. A push that only touches `docs/`, `examples/`, `.github/` or root `*.md` files does not start one, but its commits count at the next push. Use `feat` and `fix` only for changes users should receive. Never push tags by hand.
