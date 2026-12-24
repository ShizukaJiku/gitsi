# gitsi security review guide

For security teams evaluating gitsi on a managed machine. It describes what gitsi is, what it does on the machine that runs it as
an **edge**, and what it does NOT do, so a reviewer can decide whether to allow it and how (for example an exception by hash or
path, signing with an organization certificate, or a rejection). To report a vulnerability, see [`SECURITY.md`](../SECURITY.md).

## 1. What it is

A command-line tool written in Go (a single `gitsi.exe`, with no third-party dependencies: the module has no `require`). It is used
to work between two machines of the same user: the managed machine (the "edge") and another machine the user controls (the
"hub"). It moves Git repos, files and text between them, opens local tunnels to services on the hub and runs commands there.

Design principle: **the edge only makes outbound connections**. Nothing on the edge listens to the network, unless its user prepares it, as
an administrator, to replace the hub (`gitsi setup hub -reserve`, section 2). The hub can run commands
on the edge only inside an **agent session**, which comes disabled and which the edge's user opens by hand in a terminal (`gitsi agent open`); while it
is open, the hub runs commands there with that user's rights.

## 2. What it does on the edge

### Network
- **Outbound** SSH connections to the hub, always with the system's `ssh.exe` and `scp.exe` (`C:\Windows\System32\OpenSSH`).
  gitsi does not implement SSH itself.
- With `hub.tunnel_host` and `hub.tunnel_command` (edge, optional): when no address of the hub answers, ssh runs that command as
  its `ProxyCommand` to reach the hub through a tunnel the user hosts. The hub must present the host key already known for its
  address (`StrictHostKeyChecking yes`): a tunnel never pins a new key (`DECISIONS.md` D48). `setup edge -tunnel` reads the hub's key
  through it into a throwaway `known_hosts`, without logging in, and pins it only when it matches `-hostkey`.
- `gitsi tunnel-proxy <host>` (edge, only when `hub.tunnel_command` names it, D49): the `ProxyCommand` gitsi ships. It opens
  HTTPS to `<host>:443`, verified with the system's certificates, upgrades it to a WebSocket with the tunnel's service token
  in its headers, and carries ssh's bytes. ssh's own encryption and host key check still apply inside it. It listens on nothing.
- A TCP probe of the hub's SSH port (`gitsi check` diagnosis) and a UDP `Dial` that sends no data, to learn the local IP that
  reaches the hub.
- Listeners: only on `127.0.0.1`. All of them:
  - the `-L` tunnels of the services (disabled by default);
  - a test tunnel in `gitsi check`;
  - the relay of `gitsi watch`, on a random port, while it runs: the other gitsi commands of the same user send their quick queries
    through it. Both ends prove they hold the key in `ops\endpoint.json` (`DECISIONS.md` D35);
  - the control port of the gateway (`gateway` policy), while `gateway up` or a `devstack up` with edge targets runs, protected by
    a key file. It serves no network destination: those are dialed by the edge, and a `provider` target is answered in memory,
    without a port;
  - the proxy of `gitsi agent chat` (disabled by default), while it runs;
  - the debugger's tunnel of `gitsi devstack debug`, until Ctrl+C. A local `devstack debug` also reserves the debugger's port.
- It does **not** use `ssh -R` or reverse forwarding, and, unless it is a reserve, it does **not** run `sshd` or open ports reachable
  from the network. `gitsi check` verifies it and warns if anything of gitsi listened outside loopback.
- **A reserve** is an edge that may become the hub. `gitsi setup hub -reserve` (administrator, never by itself) turns on Windows' OpenSSH
  server with keys only, no reverse forwarding, and a firewall rule for the addresses of the hub and of the edges the hub admits. From then
  on those machines have a shell there as that user, and the hub keeps a copy of its repos and private values there. `gitsi setup hub
  -reserve -off` closes it. To forbid it, do not give the user administrator rights or do not allow the OpenSSH Server feature.
- `gitsi connect <machine>` (`exec` policy) opens a shell on a reserve, after checking the host key the hub introduced it with.
- `gitsi watch` (optional, opened by the user in a terminal or in the tray) keeps an outbound SSH session over which the hub sends
  **notices** (new version, item available, job finished). `watch` never receives commands; only an agent session does. With the `clip` policy on, the
  same session also carries **clipboard items** both ways (text, image or files the user copied and chose to share: the hotkey, or
  every copy with `clip.auto`).
- `gitsi agent open` (optional, `agentexec` policy, off by default) keeps an outbound SSH session in a terminal over which **the hub
  asks for commands that the edge runs with the user's rights**. It has no list of allowed commands: while it is open, the hub's
  user can do on the edge what the edge's user can. What bounds it: only the user opens it, always in a visible terminal that
  shows each command and its output (after `gitsi update` on the edge it starts again there with the new version); it closes with that terminal, after an hour without use (`-idle`) or when the policy is
  turned off; closing it ends every process it started; `-ask` asks before each command; and `audit.log` records each command
  line (up to 500 characters), folder, exit code and duration. There is no way to open it from the hub. See
  [`AGENT.md`](AGENT.md).
- `gitsi agent chat -- <program>` (optional, `egress` policy, off by default) starts that program with an HTTP proxy on `127.0.0.1`
  that needs a password generated for that run. Connections to the hosts **the hub lists** travel through an outbound SSH session and
  **the hub** dials them, so for those hosts the edge's network sees only SSH toward the hub; every other connection the program
  asks for is dialed from the edge. TLS stays end to end and gitsi does not read the content. The proxy closes with the program, and
  `audit.log` records that it was started. See [`AGENT.md`](AGENT.md).
- `gitsi devstack debug` and `deploy` from an edge (need `exec` and, to send uncommitted changes, `send`): the edge runs `git` on its own
  repository with a private index (the repository's index is untouched), sends the resulting patch through the mailbox (at most
  32 MiB) and asks the hub's gitsi to build and deploy it. The hub applies it in an isolated clone under the project's workspace
  and never sends a script. After `debug`, and not after `deploy`, the edge opens a `-L` tunnel from `127.0.0.1` to the debugger's loopback port on the hub, in
  the foreground, until Ctrl+C. `gitsi devstack proxy` (optional, `gateway` policy) keeps an outbound session open over which the hub
  reaches only the exact destinations the edge approved; the hub records that proxy's address in a 0600 file while the session
  lives. Uses are in `audit.log`.
- `gitsi mirror` (optional, set up by the user on the edge): `git.exe` fetches the branches the user chose from their origin
  (https or ssh only, never interactive) and pushes them to hidden refs of the hub's bridge repo, by hand (`mirror sync`) or every
  10 minutes while `watch` runs with `watch.mirror on`. The hub never supplies the URLs.

### Processes it starts
| Process | What for | When |
|---|---|---|
| `ssh.exe`, `scp.exe` | all traffic to the hub | always |
| `git.exe` | repos (`share`, `get`, `sync`, `publish`; `run -repo` builds a snapshot of the folder with a temporary index and pushes it to the hub) | when using repos |
| `ssh-keygen.exe`, `ssh-keyscan.exe` | create its own ed25519 key and read the hub's fingerprint | `gitsi setup edge`, `gitsi setup key` |
| `ipconfig /all`, `netstat -ano -p tcp` | diagnosis (detect a VPN, confirm there are no listeners) | `gitsi check` |
| `azd auth token` (Azure Developer CLI) | answer a devstack target with `provider: azd-token` | only while `devstack up` runs, with the `gateway` feature on and a manifest that declares the target |
| `explorer.exe` | open a folder | only when the user picks it in the tray's menu |
| Windows Terminal (`wt.exe`), or a PowerShell console | "Open a terminal here" | only when the user picks it in the tray's Repos menu |
| `powershell.exe -NoProfile -NonInteractive` | add the docker client's folder to the account's PATH (registry `HKCU\Environment`) | `gitsi docker` |
| `docker.exe` (the official, signed Docker client) | drive the hub's Docker over SSH | `gitsi docker` and when the user runs `docker` |
| `gitsi.exe` itself | `watch`'s reactions (update, pull an item, leave a report) | only when the user enabled them |
| `git.exe fetch`, `git.exe push` | `gitsi mirror`: fetch the followed branches from their origin, push those that moved to the bridge | when the user runs `gitsi mirror`, or in `watch` with `watch.mirror on` |
| `git.exe` (`read-tree`, `add -A`, `diff`, `merge-base`) | `devstack debug` from an edge: compute the changes to send, over a temporary index | only when the user runs it |
| `git.exe fetch` | the `watch.auto_fetch` reaction: update the remote branches of the repo where watch runs when it changes on the hub | only when the user enabled it |
| `gitsi.exe watch -tray` | the same binary, detached (no console) so it stays in the tray | only when the user runs `gitsi watch -tray` |
| a command the edge owner defined with `gitsi provider add` (no shell) | answer a devstack target the manifest names with `provider: <name>`; the hub only sends the name, never the command | only while `devstack up` runs, with the `gateway` feature on and the provider defined on this edge |
| whatever the hub asks for (a program, or a script for `powershell.exe`, `cmd.exe` or Git's `bash.exe`/`sh.exe`), without a console window | `gitsi agent run` on the hub | only while the user keeps `gitsi agent open` running, with the `agentexec` feature on |
| the program the user writes, in the same terminal | `gitsi agent chat -- <program>` | only with the `egress` feature |
| `notepad.exe` | open watch's log from the tray menu | only when the user picks it |

Every helper process whose output gitsi reads is started with `CREATE_NO_WINDOW`, so no console window flashes on the desktop.

### Files it writes
- `%USERPROFILE%\.gitsi\`: `config.json` (configuration), `hub-layout.json` (cache), `watch-state.json`, `workdirs.json` (the repos' working
  folders the tray lists), `mirror-state.json` and `mirrors\<name>.git` (`gitsi mirror`: its last cycles and a bare copy per mirror), `audit.log` (rotates past
  1 MiB).
- Also in `%USERPROFILE%\.gitsi\`:
  - `ops\endpoint.json`: the port and key of `watch`'s local relay; written while `watch` runs.
  - `route.json` (edge with `hub.tunnel_host`): that the hub was last reached through the tunnel, and when; removed once an
    address answers again.
  - `tunnel-token.json` (edge, `setup tunnel-token`): the tunnel's service token, readable only by the user, SYSTEM and
    administrators. It is read from stdin and is never printed or written to `config.json`.
  - `gateway\` (`gateway` policy): the targets the edge approved, with their addresses, and the control key; with `devstack up`,
    one folder per project under `gateway\devstack\`. They stay until the user removes them.
  - `devstack\`: each project's private values (`devstack config import`: database addresses, passwords) and its state. They stay
    until the user removes them.
  - `machine-id`: a random identity of the machine; `reserves.json`: the machines the hub introduced as its possible replacements, with
    their address and host key; `mandate.json`: which machine is the hub and the number of that change.
  - `unsent\`: what `gitsi send` kept because the hub did not answer, until it is sent or discarded.
  - On a reserve, `repos.reserve\`, `devstack.reserve\` and `gateway.reserve\`: the copy of what the hub holds, private values included. On a
    machine that was the hub, also `*.before-<date>\` (what only it had) and `move.json`, `move.log` (the last change of hub).
  - `verify-report.txt`: the last report of `gitsi check` (replaced on each run).
- `%USERPROFILE%\.ssh\config` (adds/replaces **only** the `gitsi-hub` block), `known_hosts` (gitsi pins the hub's fingerprint when
  the user gives it), `gitsi_ed25519` and `.pub` (its own key).
- The user's git configuration: after a change of hub, one rule `url.<new>.insteadOf <old>`, so that the clones go to the new one.
- Received items: `%USERPROFILE%\Downloads\gitsi` (or the folder the user gives). Files and folders taken to the clipboard:
  `%LOCALAPPDATA%\gitsi\clipboard\<id>\` (deleted after 7 days).
- With the shared clipboard: received files and images in `%LOCALAPPDATA%\gitsi\clipboard\<id>\` (deleted after 7 days), and in
  the tray, watch's output in `%LOCALAPPDATA%\gitsi\watch.log` (rotates past 1 MiB).
- Docker client (when `gitsi docker` is used): `%LOCALAPPDATA%\gitsi\docker\docker-cli\docker.exe`, plugins in
  `%USERPROFILE%\.docker\cli-plugins`, the `gitsi-hub` context in `%USERPROFILE%\.docker`, and that folder added to the account's
  PATH.
- Claude Code (when `gitsi agent install claude` is used): `%USERPROFILE%\.local\bin\claude.exe`, the vendor's signed executable copied
  from the hub over SSH and checked against the SHA256 the hub reports, and that folder added to the account's PATH.
- Transfer temporaries: `%TEMP%\gitsi-*` and `.gitsi-*.part` in the destination folder; deleted at the end (abandoned partial
  downloads, after 7 days).
- **Self-update** (`gitsi update`, or `gitsi watch` when the user enabled `watch.auto_update`): downloads the binary published by
  the hub, **verifies its SHA256 against the one the hub reports** and replaces its own executable (renames the current one to
  `.old` and puts the new one in place). Security tools often watch this pattern, which is why it is documented here.

## 3. What it does NOT do on the edge
- It does not scan or read the user's files on its own: it only sends what the user explicitly tells it to.
- It does not persist: no services, scheduled tasks, Run keys or autostart on the edge (`watch -autostart` is refused there). On a
  reserve, Windows' `sshd` service starts with the machine.
  `gitsi watch` is started by hand, in a terminal (closes with Ctrl+C) or in the tray (a visible icon; quits from its menu).
- It does not monitor the clipboard unless the user enabled the `clip` policy and runs `gitsi watch`; then it is notified of
  clipboard changes, and reads the clipboard only on the hotkey, or on every copy when the user turned on `clip.auto`. Auto mode
  skips copies marked private by password managers. Every item sent or received is recorded in `audit.log` (never its content).
- It does not elevate privileges: it runs as the user and does not need more. Only preparing a reserve, or ending it, needs a console the
  user opened as an administrator.
- It uses no hiding techniques: no code injection, no obfuscation or packing. It is built **with** its symbol table (and without
  the build machine's paths), which makes it easier to inspect.
- It does not contact the Internet or cloud services on its own: its own traffic goes only to the hub address the user configured.
  Three optional features open other connections, and only where the user points them: `git.exe` toward the origins of
  `gitsi mirror`, the destinations the user approved for the `gateway` policy, and what the program started by `gitsi agent chat` asks for.

### But the binary CONTAINS code that does not run on the edge (transparency)
There is a single `gitsi.exe` for both roles, so the file includes, besides the edge's code, the code of `gitsi setup hub`, which
**only runs on the hub, or on an edge the user prepares as a reserve, and requires an Administrator** (the command checks it and refuses
otherwise). That code, which static
analysis of the file will see, can:
- install/start the `sshd` service and set it to start automatically (`Set-Service`, `Start-Service`, `Add-WindowsCapability`);
- write to the registry at `HKLM:\SOFTWARE\OpenSSH` (the SSH server's default shell);
- edit `sshd_config` (hardening it: no passwords) and `authorized_keys` / `administrators_authorized_keys`;
- create/replace the `gitsi-ssh` firewall rule (the edge's IP only) and adjust permissions with `icacls`.

Also only on the hub, and without an administrator, `gitsi update` downloads the latest release from `github.com` over HTTPS, checks
its SHA256 and replaces the hub's executable. On the edge the same command only asks the hub.

Windows API calls, all to the system's own DLLs through Go's standard library (no own or third-party DLLs):
- `shell32!IsUserAnAdmin`, to know whether the process is an administrator;
- for the shared clipboard and the tray (only with the `clip` policy on, or `watch -tray`): `RegisterHotKey` (the user's send
  hotkey; a global hotkey, not a keyboard hook: it sees no other keys), `AddClipboardFormatListener`,
  `GetClipboardSequenceNumber`, `OpenClipboard`/`GetClipboardData`/`SetClipboardData` (text), `Shell_NotifyIconW` and a popup
  menu, a hidden window and its message loop, and `CreateMutexW` (one watch per user);
- on the hub only, `RegSetValueExW` on `HKCU\Software\Microsoft\Windows\CurrentVersion\Run` (value `gitsi-watch`), when the user
  runs `gitsi watch -autostart on`;
- the rest of the clipboard, tray and dialog calls of `user32`, `gdi32`, `msimg32`, `kernel32`, `ole32` and `shell32`: drawing the
  menu and the icon, images and file lists (`DragQueryFileW`, `GetDIBits`), and the tray's dialogs (`MessageBoxW`,
  `SHBrowseForFolderW`); `ntdll!RtlGetVersion` reads the Windows version;
- process trees that stop together (tunnels, jobs, devstack tools): job objects (`CreateJobObjectW`, `SetInformationJobObject`,
  `AssignProcessToJobObject`, `QueryInformationJobObject`, `TerminateJobObject`). A process is started suspended, put in its job
  and resumed with `ntdll!NtResumeProcess`, so that no child of it escapes the job;
- file locks, so two gitsi processes do not write at once: `LockFileEx`, `UnlockFileEx`;
- the console: `SetConsoleMode` hides a password while it is typed; `GetOEMCP` and `MultiByteToWideChar` read program output as
  UTF-8.

## 4. Verification (check it yourself)
- **Full source code** in the project repository.
- **Reproducible build**: `scripts/build.ps1` (Go version in `go.mod`), with `-trimpath` and the commit's date. The binary carries
  build information readable with `go version -m gitsi.exe` (git revision and date) and with `gitsi version`. Each GitHub release
  publishes `SHA256SUMS.txt`.
- **No external dependencies**: `go.mod` declares no third-party module; everything is the Go standard library.
- **Opt-in policy** (section 5): sensitive features come disabled.

## 5. Feature policy (opt-in)
**Disabled** by default: `send` (send to the hub), `take` (bring from the hub), `exec` (remote execution and Docker), `services`
(tunnels), `clip` (shared clipboard), `gateway` (approved TCP destinations), `agentexec` (the hub runs commands on the edge) and
`egress` (an agent on the edge goes out through the hub). Only Git works from the start. They are enabled one by one, explicitly (`gitsi policy set <feature> on`, or answering "y"
when gitsi asks at the terminal on first use), and are **audited** in `audit.log` (action, name, size; never content). `gitsi
watch`'s automatic reactions come disabled and are enabled separately. When the hub shares its mailbox (`mailbox.shared`), what
reaches an edge may come from another edge of the same user, not only from the hub; with `watch.auto_take` it lands in its
folder automatically, as what the hub leaves does.

## 6. If a security tool flags it
Data that would help understand why (usually only visible in the security console):
1. Name and type of the detection (machine learning, behavior, hash reputation, IOC).
2. Severity, associated tactic and technique, and the action taken (quarantine / removal).
3. Path and hash of the affected file, and **which process wrote or ran it** (e.g. `scp.exe` during `gitsi update`).
4. When: on download, on execution or on rename (self-update renames the executable in use).

Note: some endpoint protection products quarantine Go binaries built without a symbol table (`-s -w`). That is why the build keeps
the symbols.

## 7. Threat model
What each party can do, so that the decision to allow gitsi is an informed one. One person owns all the machines: gitsi has no users
and no roles inside a hub.

| If this happens | What it gives | What limits it | How to take it back |
|---|---|---|---|
| An edge is compromised | The hub's user: shell, repos, private values. The same on every reserve | The key and the address the firewall admits; nothing reaches the other edges by itself | On the hub, `gitsi setup hub rm <name>`; on each reserve, `gitsi setup hub -reserve` again |
| The hub is compromised | All it holds; the gitsi the edges install, since they take it and its SHA256 from the hub; a false replacement introduced to the edges; a shell on the reserves; commands on an edge while its owner keeps `agent open` | Installing on the edge is a command or an opt-in reaction; every new replacement is printed and audited; `agentexec` is off | On each edge, `gitsi setup edge` to another hub; on a reserve, `gitsi setup hub -reserve -off` |
| A machine is stolen | What its user has. The SSH key has no passphrase | The firewall, unless the thief also has the tunnel's token | As for an edge, plus a new tunnel token. Encrypt the disk: a reserve holds a copy of the hub |
| A key leaks | A login as the hub's user, from an address the firewall admits or through the tunnel | The firewall; no passwords | `gitsi setup key`, then `-retire-old`, and `-reserve` again on each reserve |
| The tunnel's token leaks | Reaching the hub's SSH server from the internet | It still asks for a key, and through a tunnel ssh accepts only the host key it knows | A new token at the provider, then `gitsi setup tunnel-token` |
| A release is replaced | The hub, and from it the edges | HTTPS and SHA256, which come from the same release: they find corruption, not a replaced release | A new release |
| Another machine has the hub's address | Connection attempts | The host key: ssh stops. Pair with `-hostkey` so that the first time is checked too | Nothing to take back |

What follows from it:
- Admitting an edge is giving it the hub's account. The feature policies protect the owner of the edge, not the hub: the hub does not
  check them.
- The name an edge gives is what it says. The hub's audit is written by that same account, so it is a record and not a proof.
- Prepare the hub with an account that is not an administrator when it does not have to move to another machine: closing and opening the
  SSH server during a move needs one.
