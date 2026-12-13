# gitsi-lab

`cmd/gitsi-lab` launches the shipped CLI as a subprocess against a temporary OpenSSH server. Each pair has
separate hub and edge homes, private keys, SSH configuration and mailbox. The lab does not import product packages.
Unit tests own internal behavior. Existing `internal/e2e` suites cover additional platform and dependency-specific cases.

## Local run

Use an unprivileged account on a disposable development machine with Git, Go (see go.mod), ssh, ssh-keygen,
ssh-keyscan and sshd. The server runs in the foreground on a random loopback port for the lifetime of the test.
The lab never installs or starts an OS service. The temporary profiles isolate application files. Commands still
run as the current account, so only test trusted builds.

From the repository root on Ubuntu or WSL with OpenSSH Server installed:

```sh
go build -o gitsi ./cmd/gitsi
go build -o gitsi-lab ./cmd/gitsi-lab
./gitsi-lab -sshd /usr/sbin/sshd -report lab.json
```

Use a Linux filesystem for the temporary home and keys. When building from Windows, cross-compile both binaries
with GOOS=linux, copy them into WSL and run the Linux lab there. On macOS use the native build and /usr/sbin/sshd.
On Windows use a test host with OpenSSH Server installed and Windows PowerShell as its configured SSH shell.

```powershell
go build -o gitsi.exe ./cmd/gitsi
go build -o gitsi-lab.exe ./cmd/gitsi-lab
.\gitsi-lab.exe -sshd "$env:SystemRoot\System32\OpenSSH\sshd.exe" -report lab.json
```

## Windows edge against a WSL hub

Run the following from PowerShell at the repository root with Ubuntu, localhost forwarding and Linux OpenSSH
Server available. The WSL distribution needs an executable mount for the build folder and a free loopback port
22440. The helper starts its own temporary server, with no dependency on a running system sshd service.
The two processes exchange public descriptors over standard input and output. Each private key stays in its own OS.

```powershell
go build -o gitsi.exe ./cmd/gitsi
$previous = $env:GOOS
try {
    $env:GOOS = 'linux'
    go build -o bin/lab/gitsi ./cmd/gitsi
    go test -c -o bin/lab/hub.test ./cmd/gitsi-lab
} finally {
    $env:GOOS = $previous
}
$env:GITSI_LAB_WSL_HELPER = (wsl -d Ubuntu -e wslpath -a bin/lab/hub.test).Trim()
$env:GITSI_LAB_REPORT = Join-Path $PWD 'lab.json'
go test -count=1 -v ./cmd/gitsi-lab -run '^TestWindowsToWSL$'
```

Set `GITSI_LAB_WSL_DISTRO` and adjust the wslpath command for a different distribution. Set
`GITSI_LAB_WSL_SSHD` to a Linux path for an alternative sshd. For the
[Win32-OpenSSH key negotiation issue](https://github.com/PowerShell/Win32-OpenSSH/issues/2140),
the Windows client retries the same fingerprint check using the ssh-keyscan bundled with a standard
Git for Windows installation. A mismatched fingerprint still fails pairing.

## Acceptance contract

The independent catalog in `cmd/gitsi-lab/suite.go` has 42 scenarios per pair. Every check uses command exit codes,
observable output, files or a network response. A failed assertion fails the pair regardless of the coverage percentage.
Missing checks remain in the denominator, including checks blocked by a pairing failure. A catalog test detects deleted,
unexpected or duplicated scenarios. The minimum scenario coverage is 95% per pair.

| Area | Cases | What is checked |
| --- | ---: | --- |
| Pairing, policy, status, execution and updates | 9 | Wrong fingerprint, pinned pairing, version, configured host, disabled execution, opt-in, native update check, output and exit code |
| Mailbox | 7 | Text, multi-chunk binary and folder round trip, outbox, preview, retention and deletion |
| Jobs | 6 | Start, reconnect, follow, tail, stop (including a Windows child process) and JSON status |
| Watch and services | 4 | Live outbox event, real SSH local forwarding and catalog listing/removal |
| Providers and maintenance | 6 | Disabled provider, registration, listing, removal, cleanup and uninstall previews |
| Git and build outputs | 10 | Share, discover, clone, sync, uncommitted snapshot, interactive and background artifacts, mirror add/sync/remove |

Each hub publishes its own executable only. A foreign edge must reject a missing update for its platform.
A local Git URL rewrite makes the mirror origin deterministic. Service forwarding targets the lab's own loopback
SSH banner. The lab never interacts with the real desktop clipboard. GUI, full gateway traffic, destructive upgrades
and key rotation are outside this SSH catalog.

## Devstack contracts

CI runs the Devstack tests on Linux with Docker Compose and a disposable project per suite.
The tests invoke the public CLI, check exit codes and JSON, and compare the applied plan with running Compose
services. They cover default and overlapping selections, fragments, dependency direction, conflicts, read-only
planning, missing keys, atomic imports, private value redaction, environment isolation and incremental start/stop.
The lifecycle sequence intentionally shares state. The recovery scenario checks that a Compose parse failure preserves the running project and that deployment resumes after restoring the file. Each suite removes its Compose project on cleanup.

For an explicit local run on a disposable Docker host with the default context and BusyBox 1.37 available:

```sh
go build -o gitsi ./cmd/gitsi
GITSI_LAB_DEVSTACK_BINARY="$PWD/gitsi" go test -count=1 -v -run '^TestDevstack' ./cmd/gitsi-lab
```

Leave GITSI_LAB_DEVSTACK_BINARY and GITSI_LAB_BINARY unset to skip the Docker and SSH lab suites.
Run `go test -cover -run '^Test.*Contract$' ./internal/devstack` for the fast contract tests.
They use temporary directories and public Go APIs to verify manifest inheritance, selection, private value
storage, input parsing, remote destination validation, publication and local mailbox transfers without opening
network connections. The percentage
from this command measures only the selected tests against the Devstack package.

## CI coverage

On pull requests, pushes to main and release checks, ci.yml requires **95% statement coverage across the Go
project**. Each native runner instruments all packages in ./... on Windows, Linux and macOS. The Linux lab adds
the lab test profile and counters from the instrumented CLI used by the SSH and Devstack scenarios. The optional
Tailscale matrix runs separately via lab.yml.

The calculator in scripts/coverage counts each source range once, weighted by its statement count. A hit on any
runner covers that range. Platform-specific files and zero-hit blocks remain in the denominator. Missing profiles
fail the job. The gate compares exact counts before rounding and publishes project-coverage.out even below target.
Scenario completion per SSH pair is a separate metric.

## Activate the optional Tailscale matrix

1. Use a dedicated test tailnet. Define `tag:gitsi-lab` owned by administrators and grant connections only between
   nodes with that tag on TCP 22440-22442. Remove any broader default access in this dedicated network.
   The following is an example policy for a new lab tailnet.

   ```json
   {
     "tagOwners": {"tag:gitsi-lab": ["autogroup:admin"]},
     "grants": [{"src":["tag:gitsi-lab"], "dst":["tag:gitsi-lab"], "ip":["tcp:22440-22442"]}]
   }
   ```

2. In GitHub create the `gitsi-lab` environment, restrict deployments to main and review access to that environment.
   Configure a [Tailscale federated identity](https://tailscale.com/docs/features/workload-identity-federation)
   for GitHub Actions with Auth Keys write scoped to `tag:gitsi-lab`. Use the GitHub issuer
   `https://token.actions.githubusercontent.com` and the exact environment subject emitted by the repository.
   With the standard name-based subject it is `repo:ShizukaJiku/gitsi:environment:gitsi-lab`. Check for numeric
   IDs or a custom subject template before registering it. Do not use a wildcard subject.
3. Put the identity's client ID and audience in GitHub environment **variables** named `TS_CLIENT_ID` and
   `TS_AUDIENCE`. The [Tailscale action](https://tailscale.com/kb/1276/tailscale-github-action) uses OIDC
   and ephemeral nodes. No reusable auth key is stored in the repository.
4. After the workflow is on main, choose Actions > Gitsi lab > Run workflow, select main and enable Tailscale.
   Allow at least three concurrent runners. For a retry rerun all jobs together. Each attempt uses new identities.
   Review the three lab artifacts. Each edge must report three hubs, giving nine pairs and 378 planned checks.

The three runners exchange public SSH keys, runner usernames and tailnet IPv4 addresses via short-lived GitHub
artifacts scoped to the run and attempt. These descriptors and test logs can be visible in a public repository.
Private key files stay on the disposable VMs. Each remote listener binds to the runner's Tailscale IP and accepts
only the corresponding edge's key. Same-machine checks use loopback. A completion marker keeps the hubs alive
until the other edges finish. Missing peers time out and fail the run. The Windows SSH shell and firewall setup
steps are for the disposable hosted runner only.

Network runs are manual to control [Tailscale usage](https://tailscale.com/pricing). Three connected nodes
running for ten minutes each use roughly 30 ephemeral resource minutes. Check eligibility and current limits
before enabling scheduled runs.

## Tool checks by flow

| Flow | Machine | Check |
| --- | --- | --- |
| Local Git operations such as sharing, cloning and syncing | Edge | `git --version` |
| Bridge and working-clone operations | Hub | `git --version` |
| Pairing, remote commands and transfers | Edge | `ssh -V`, `ssh-keyscan` available on PATH, and `scp` available for transfers |
| Serving SSH sessions | Hub | `sshd -t` for the configuration used by the hub |
| Devstack Compose configuration and deployment | Machine running the Compose CLI | `docker compose version` and `docker info --format '{{.OSType}}'` against the selected engine |

Container workloads that require Linux need an engine reporting `linux`. A local engine in Docker Desktop and a
remote Linux engine represent separate acceptance cases.

## Release archives

Run `pwsh -File scripts/build.ps1 -Dist -SkipTests` with PowerShell 7.4 or later to build the six release archives.
The two Windows ZIP names stay the same. Linux and macOS archives have an executable `gitsi` entry and use
`tar.gz`. `SHA256SUMS.txt` covers the archives built by that invocation. Use `-DistDir` for an isolated output
directory and `-Platform` to package selected systems. Packaging and platform acceptance are separate steps.
