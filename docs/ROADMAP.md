# gitsi roadmap

Planned improvements, in suggested order. When one is done it leaves this list, and whatever it decides goes to `DECISIONS.md`.

1. **Cross-platform support (in progress after 3.0.0).** The target is a Go implementation with Windows, Linux and macOS
   on either side in any pair, including the tray on all three.
   - Keep shared behavior in Go. Use small platform-specific Go adapters for operating system APIs where needed, and
     replace runtime scripts tied to a single shell where practical. Inventory remaining scripts and record their purpose.
   - For Git, OpenSSH and Docker Compose, document which commands need each tool, where it must run, and which environments
     the project has verified. Detect missing tools when their features are used. Where an environment cannot run a tool,
     evaluate a supported host or backend and verify that the same user-facing contract holds.
   - Evaluate release builds for Windows, Linux and macOS. Use native CI runners to build and smoke-test the binaries.
     Verify installation and dependent features on each supported platform before publishing those artifacts.
   - Unix hubs can publish a native executable, prepare a Git snapshot, run shell commands and supervise background jobs.
     Setup leaves SSH and the firewall to the operator. See the README for clipboard requirements.
   - Implement the tray, hotkeys and private clipboard handling on Linux and macOS. Finish macOS image and file support.
   - Continue migrating Windows provisioning. The detached supervisor and the clipboard adapter use native Windows APIs.
     Run the desktop acceptance tests and preserve access to legacy job records.
   - Run the [gitsi-lab matrix](TESTING.md) over Tailscale for all nine hub/edge pairs. The Linux and Windows
     loopback suites and the Windows edge to WSL hub suite have passed locally. Verify key rotation, full
     uninstall, diagnostics and custom home discovery.
     Run desktop tests on each OS before declaring parity.
2. **Several hubs (profiles)** selected per command.
3. **devstack `up` from an edge without the VPN, through the edge that has it** (#58, second part). Today `doctor` and `up` on
   the second edge only say which edge serves each destination, and the stack is brought up from that edge. The step after is
   a new `via` option of `up` naming that edge (user@machine), as `devstack proxy` already does for builds: the hub keeps the selection's
   destinations served by the named edge (its `devstack connect`), and the second edge brings up the stack without their
   addresses. To decide: what the hub does when that edge leaves mid-session (fail the stack or wait), and whether that choice is
   remembered per environment.
4. **Folder sync without Git**, started by the edge, based on manifests and without silent conflicts.
5. **A shell that keeps its state in agent sessions** (folder, variables), if running each command as a new process proves to be
   too little.

## Portability inventory

| Dependency | Where it is needed | Migration work |
| --- | --- | --- |
| PowerShell | Windows provisioning and the shell for user commands on Windows hubs | Continue moving provisioning logic to Go. PowerShell completion remains an integration with the user's selected shell. |
| OpenSSH | Client on the edge and server on the hub for paired operations | Verify both roles on each OS. Keep host configuration separate from running the CLI, and diagnose missing client or server capabilities where needed. |
| Git | On the machine performing repository operations, including the hub for repository-backed Devstack builds | Check availability in repository workflows. Exercise non-repository commands with no Git installation in a test environment. |
| Docker Compose | Devstack manifest and Compose workflows. A Docker engine is needed where containers actually run. | Document supported Docker contexts and engine locations. Verify the workloads on those engines, including Linux containers where required. |
| PowerShell scripts in scripts/ | Windows packaging, legacy E2E and developer utilities | Track separately from installed CLI dependencies. CI builds and starts the Go CLI on Windows, Linux and macOS. The release workflow packages all six archives and runs native archive smoke checks. |

