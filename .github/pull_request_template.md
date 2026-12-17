## What and why
<!-- What changes for the user, and why. Name the issue it closes: Closes #N -->

## Checks
- [ ] A test shows the change, and failed before it.
- [ ] `go vet ./...` and `go test ./... -count=1` pass.
- [ ] When touching ssh, the protocol, `serve`, jobs or `watch`: `scripts/e2e-ssh.ps1`. When touching concurrency: `scripts/race.ps1`.
- [ ] `CHANGELOG.md` has an entry for what users see, and the version in `internal/version/version.go` is raised.
- [ ] The docs that describe it are updated (`README.md`, `docs/`).
- [ ] No real names: companies, projects, services, machines, users or private addresses (code, tests, docs, commits).

- [ ] I accept the [contributor license agreement](https://github.com/ShizukaJiku/gitsi/blob/main/CLA.md).

By opening this pull request I agree that my contribution is licensed under the [GNU AGPL v3.0](https://github.com/ShizukaJiku/gitsi/blob/main/LICENSE), and I follow the
[code of conduct](https://github.com/ShizukaJiku/gitsi/blob/main/CODE_OF_CONDUCT.md).
