# Onigirazu: notes for coding agents

Single Go binary that runs Ansible playbooks over SSH and WinRM, without Python on the hosts.
Setup, PR workflow and merge rules are in [CONTRIBUTING.md](CONTRIBUTING.md); this file holds what is easy to miss.

## Commands

```bash
make build                                    # bin/onigirazu, bin/onigirazu-test, embedded agents
go test ./internal/modules -run TestName -v   # one test
go test -race -timeout=10m ./...              # everything, as in CI
make lint                                     # golangci-lint v2
gofmt -s -l . && goimports -l .               # both must print nothing
make hooks                                    # pre-commit: gofmt, generated table, lint
```

## Layout

- `cmd/`: entry points. `internal/cli`: commands.
- `internal/parser`, `internal/inventory`, `internal/expression`, `internal/template`: playbooks, inventories, Jinja.
- `internal/engine`: plays and tasks. `internal/executor`, `internal/ssh`, `internal/winrm`: running on hosts.
- `internal/modules`: one file per module plus its `_test.go`. `pkg/types`: shared types.
- `internal/managed`, `internal/state`, `internal/rollback`: managed state and undo.
- `e2e/cases/`: playbooks run on real VMs. `compat/`: comparison with Ansible.

The flow of a run is in [docs/architecture.md](docs/architecture.md).

## Rules

- Behavior follows the current ansible-core. Check what Ansible does before changing playbook semantics, module arguments or output.
- New module: follow [the module guide](docs/MODULE_DEVELOPMENT_GUIDE.md). Register it in `internal/modules/registry.go`, and add it to `checkModeModules` if it supports check mode; otherwise check mode skips it.
- Never keep an executor in a module struct: one module instance serves all hosts, so every command would go to the first host. Use `runOnHost` or `runShellOnHost`.
- In check mode a module reports the change and changes nothing.
- `internal/modules/module_args.go` is generated. After changing module arguments run `go generate ./internal/modules` and commit the result.
- `serve` and `listen` keep resources that left the playbook. Do not make removal the default there.
- Secrets must not reach logs: log through `internal/logger`, which redacts registered values.
- CodeQL treats string literals containing "password" or "secret" as sensitive data and follows them into templates and checksums. Keep those words out of error messages in code that feeds `internal/expression`.
- Update the matching page in `docs/` and `CHANGELOG.md` (`Unreleased`) in the same pull request.
- Examples and tests use `example.com` and RFC 5737 addresses, never real hosts.

## Releases

Merging a `feat` or `fix` commit to `main` publishes a release, unless it only touches `docs/`, `examples/`, `.github/` or root `*.md` files. Use those prefixes only for changes users should receive. Never push tags by hand.
