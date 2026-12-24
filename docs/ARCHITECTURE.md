# gitsi architecture

> **gitsi**: a bridge between a hub (which serves) and an edge (which initiates all connections).
> A single Go binary, two roles. Principles in `PHILOSOPHY.md`; current decisions in `DECISIONS.md`.

## 1. Invariants

Summary of [`PHILOSOPHY.md`](PHILOSOPHY.md):

1. **Only consume, never expose.** The edge starts every connection and only listens on `127.0.0.1`. The *type* enforces it: the
   `Transport` interface has no reverse forwarding API and no way to listen outside loopback, so it cannot be asked for by mistake.
2. **The hub never initiates anything toward the edge.** Every hub -> edge flow happens because the edge pulls it (the *mailbox*
   model), or inside a session it holds open. Only an agent session, which the edge's owner opens by hand, lets the hub ask for
   commands there.
3. **Explicit opt-in**: whatever moves content or runs something is disabled by default and audited.
4. **Transport = the system's `ssh.exe` and `git.exe`**, behind interfaces.
5. **Content-agnostic**: integrity and a record, not judgment.

Gateway TCP forwarding is implemented by `internal/gateway` and registered by `internal/modules/gatewaycmd`. The SSH session uses the existing `serve` capability dispatcher. Deployment, permissions and commands are described in [GATEWAY.md](GATEWAY.md).

## 2. Core idea: the hub as a service over stdio on SSH

Instead of remote PowerShell scripts for everything, the edge runs the **same binary** on the hub:

```
edge:  gitsi send photo.png
           |  ssh.exe ... user@hub  gitsi serve --stdio        (the edge starts it; no new ports)
           v
hub:      gitsi serve --stdio  <-- framed protocol over the SSH channel's stdin/stdout
```

Benefits: no extra ports on the hub (only 22), **binary** flows without corruption (PowerShell pipes cannot carry them), resumable
transfers, checksums, compression, manifests for folders, and a single place for the hub-side logic. Git commands and tunnels
keep using `git.exe`/`ssh.exe` directly.

## 3. Layers and packages

```
cmd/gitsi            entry point (only calls app.Run)
internal/
  app                composition root: registers the modules, dispatches, enforces preconditions (policy, hub) and help
  module             Module/Command/Env contract, roles (edge|hub) and interleaved flag parsing
  -- core (leaves or nearly) --
  par                a bounded number of independent tasks at a time
  config             ~/.gitsi/config.json: role, hub, policy, services (atomic writes)
  fault              errors with category, cause and action; exit codes (leaf)
  fsx                atomic file writes and reads with retry (leaf)
  cleanup            retention rules: hub mailbox and jobs, partial downloads and -clip copies on the receiving machine, the mailbox a change of hub set aside
  safe               validation of names, branches and paths that end up in PowerShell commands (leaf)
  policy             per-feature permissions and the audit log
  prompt             the y/N question of the commands that ask first (leaf)
  progress           console progress (phases, transfers) (leaf)
  version            version, commit and build date (leaf)
  winps              launches powershell.exe without the PSModulePath inherited from PowerShell 7 (leaf)
  procx              helper processes without a console window of their own; detached processes for the tray; process
                     trees that stop together (job objects: a tunnel's ssh.exe) (leaf)
  workdirs           the working folders of the bridge's repos on this machine, for the tray (~/.gitsi/workdirs.json)
  ident              the user@machine identity of an edge and its validation (leaf)
  machines           the hub's register of machines: identity, alias, names
  testhome           tests only: TestMain with a temporary profile (nothing touches the user's real data)
  -- system adapters --
  transport          Transport interface + SSHExec (ssh.exe/scp.exe): Run, Stream, Forward (-L only); optional
                     capabilities by type assertion: Executor (live output), Fetcher (download), *Diagnostics (stderr),
                     Router (the tunnel: Tunneling, Recheck);
                     before each connection Locate picks the hub's address, or its Proxy (the tunnel, D48) when none answers
  gitx               git.exe wrapper (injectable Runner)
  clipboard          reading and writing the desktop clipboard (Win32 on Windows)
  desktop            the user's desktop through the Windows API (syscall): hotkey, clipboard listener and counter, direct
                     text, tray icon, glyphs and the executable's icon resource (drawn in code), menu with submenus and dialogs,
                     single-instance lock, the hub's logon entry
  install            publishing the binary itself (moves the previous one aside when in use) and hashes
  dockercli          the official docker client for the edge: publish it on the hub, download and verify it, account PATH, context
  -- protocol and mailbox --
  proto              versioned hub<->edge frames and the base64 text wire (armor) (leaf)
  hub                protocol server (Serve + Handler); it does not know the CLI
  hubssh             the one ssh transport to a hub, built from the edge's configuration (every command, setup and doctor)
  wstunnel           the edge's tunnel client: TLS, the WebSocket upgrade with a service token, RFC 6455 frames (standard library)
  wstunnel/wstest    tests only: a local TLS WebSocket server for the tests of wstunnel and tunnel-proxy
  hubclient          opens the `serve --stdio` session through Transport (the hub finds its gitsi in its own config)
  mailbox            mailbox store (Store), the hub's Handler and the edge's Client; pure domain, no CLI
  archive            safe tar of folders and of what Explorer copies (no links, no paths that escape)
  watch              hub notices to the edge: the hub's Handler (watches binary, outbox, jobs, repos), the edge's Client (reconnects);
                     the session also carries the shared clipboard both ways
  clip               the shared clipboard: the item, its frames, the hub's slot and the Sharer (read, filter, send, receive, write)
  localauth          how two gitsi processes of the same user recognize each other over loopback: a key that never crosses the socket
  opsrelay           quick hub operations and short serve sessions share the sessions of watch (decision D35)
  shellcmd           a script in PowerShell, cmd, bash or sh with its exit code and its output as UTF-8
  agentexec          agent sessions (AGENT.md): the edge runs the hub's commands, the hub publishes the session on its loopback
  gateway            TCP destinations through the edge's session, build proxy and agent egress (GATEWAY.md)
  devstack           the engine of `devstack`: manifest, plan, builds, Compose, checks and undo (DEVSTACK.md)
  hubop              the hub operations behind `gitsi __hub` (HUB-OPS.md)
  mailview           how the mailbox's items are shown, to the CLI and the tray
  mirror             the hub's record of each edge's origin mirrors: the report (KindMirror), its validation, the store, the Handler
  layout             the hub's layout (Home, Repos, Binary, Mailbox, Jobs): computed by the hub, sent in the greeting
  hubview            how the edge discovers it (greeting + 10 min cache per user@host:port)
  bridge             how the edge reaches the hub's bare repos: their git URL and the hub operation that creates one
  -- features (one package per CLI group) --
  modules/
    provision        setup edge | hub | key | move | tunnel-token, move here, config, uninstall
                                                         (OpenSSH, firewall, keys, ~/.ssh/config; HubTransport: the route to
                                                          the hub, another address or the tunnel, remembered in route.json)
    repo             share get sync publish list status (get on the hub: working clone of the local bridge)
    mirrorcmd        mirror add ls rm sync (edge)       (origin branches into the bridge's hidden refs/gitsi/mirror/*)
    drop             send take (both roles)             (mailbox: files, folders, text, clipboard)
    services         svc add rm ls up                    (-L tunnels in the foreground)
    remote           run, job start ls logs stop get     (jobs.go: commands; jobs_hub.go: scripts that run on the hub)
    agentcmd         agent open chat install (edge), run ls host (hub)     (agents that use the other machine, AGENT.md)
    doctor           check                               (diagnosis of edge and hub, report, active tests)
    policycmd        policy
    update           update [-check | -publish]
    watchcmd         watch (both: notices and clipboard; -tray, -autostart on the hub), edges (hidden)
    machinescmd      machines [rename]                   (the hub and its edges, their aliases)
    tunnelcmd        tunnel-proxy (edge, hidden)            (the ProxyCommand that carries ssh through the hub's tunnel)
    cleancmd         clean [-dry-run]                    (applies retention on the spot)
    dockercmd        docker                              (edge: sets up the official docker against the hub's Docker)
    statuscmd        status                              (gathers the read-only probes app hands it: drop.Pending,
                                                         remote.Jobs, watchcmd.Listening, repo.Here)
    completion       setup completion [-print | -off]    (fixed block in the PowerShell profile; app gives the candidates)
    devstackcmd      devstack plan up status stop undo debug proxy config ... (both roles)
    gatewaycmd       gateway up down status edge target profile ... (both roles)
    providercmd      provider add ls rm (edge)           (commands the edge offers to a devstack target)
    hubcmd           __hub (hidden)                      (runs the operations each module declares)
    servecmd         serve --stdio (hidden; gets from app one handler per module that serves the session: mailbox, watch, mirror,
                                                         gateway, hub operations and agent; they share it through hub.Mux)
  e2e                tests with the real binary as a process and against a disposable real sshd (opt-in)
```

Each feature is a **Module** that declares its commands, the role they apply to, their place in the CLI (`Group`, `Shortcut`) and
their preconditions (`Feature`, `NeedsHub`), and for tab completion its options (`Flags`) and the values it proposes
(`Complete`). `app` serves `gitsi __complete` from the registry: commands and groups by role, subcommands, options and values. The
**role** (edge/hub) is a saved property of the machine, never detected. Adding a capability = adding a package under `modules/`
and registering it in `app`; the core is not touched.

### 3.1 CLI map
```
setup   edge | hub [ls | rm | -reserve] | key    set the machine's role, the hub's edges, prepare a replacement, change the key
        move | tunnel-token | completion copy the hub to another machine, the token of its tunnel, Tab in PowerShell
move    here [-force]                    change which machine is the hub
repo    share get list sync status publish
mirror  add ls rm sync
svc     add rm ls up
job     start ls logs stop get
agent   open chat install (edge) | run ls host (hub)       commands on the edge while it keeps a session open; a way out by the hub
devstack / gateway / provider             a versioned Compose selection; private TCP destinations; the edge's providers
check   [--active]                       diagnosis
run, connect, update, policy, config, watch, machines   top level (watch also on the hub, for the clipboard)
clean, docker                           top level
daily use: status send take share sync publish (status, send and take are top level)
```
One way to do each thing: no aliases.

### 3.2 Errors, exit codes and output modes
- **`internal/fault`** (leaf package): `fault.Error{Kind, Msg, Hint, Err}`. `fault.Classify(stderr, Where)` recognizes the typical
  `ssh`/`scp`/`git` failures (rejected key, changed fingerprint, network, name that does not resolve, binary missing on the hub)
  and **never invents a cause**: when it does not recognize the text, the caller keeps its original message. The transport
  classifies when ssh itself fails (code 255), `Stream` and the tunnels capture their stderr (`StreamDiagnostics`,
  `TunnelDiagnostics`), and the dispatcher prints cause + action with its category's code.
- **Exit codes** (CLI contract): 0 ok, 1 generic, 2 usage, 10 configuration, 11 network, 12 authentication, 13 fingerprint, 14 gitsi
  missing on the hub, 15 feature disabled, 16 integrity, 17 timeout. `run` propagates the remote command's (`module.ExitError`).
- **Deadlines**: every ssh/scp connection uses `ConnectTimeout=10`.
- **Output modes** (`module.Env`: `Verbose`, `Quiet`, `JSON`): global flags only *before* the command. `-v` turns on
  `SSHExec.Trace` (one line per ssh/scp with the shortened command and its duration, to stderr); `-q` suppresses progress and
  side information; `--json` makes stdout JSON only, and the dispatcher refuses it (code 2) for a command that does not declare
  `module.Command.JSON`.
- **Diagnostics with `-v`, no log files**: each command is one operation with a random ID (`app.newOpID`, shown in the first
  `[v]` line). It travels in the edge's greeting (`proto.Hello.Op`, `Verbose`; `proto.WithOp` carries it in the context). A hub
  asked for it writes one `[hub] op <id>: ...` line per frame served (time, error) to its stderr, and the edge shows it. ssh
  runs with its own `-v`, whose lines never reach classification or the user: `transport.sshPhases` turns them into milestones
  (connected, authenticated, command, first output) on each `[ssh]` line. `scripts/measure-ssh.ps1` summarizes them on a real
  edge.

### 3.3 The hub's layout: the hub decides it and announces it
- `layout.ForHub(cfg, profile)` computes `Home` (config.home or `<profile>/.gitsi`), `Repos` (config.repos_dir or `<Home>/repos`)
  and hangs the binary, the mailbox and the jobs from `Home`. It is the only place with that rule.
- `serve --stdio` includes it in the greeting (`proto.Hello.Info`, an open map: adding keys does not break an older client, so the
  protocol version does not change).
- The edge asks for it with `env.HubLayout(ctx)`; on the hub, the same method computes it. `hubview.Resolver` caches it for 10
  minutes in `~/.gitsi/hub-layout.json` and validates the cache and **everything the hub announces** (those paths end up in
  PowerShell commands). A hub that does not announce it asks for `gitsi update -publish`.
- Path-free start: the launch command (`hubclient.launchFromHubConfig`) reads the hub's `~/.gitsi/config.json` to find its
  `gitsi.exe`; when that fails, it tries `gitsi` from the PATH.

### 3.4 Patterns

Dependencies (checked with `go list`): no cycles. **No module depends on another module**; `app` is the only composition root
(e.g. each module that serves the session gives `serve` its handler as a function: `servecmd.New(drop.HubHandler,
watchcmd.HubHandler, mirrorcmd.HubHandler, gatewaycmd.HubHandler, hubcmd.HubHandler, agentcmd.HubHandler)`, and the hub
operations each module declares with `HubOps()` reach `gitsi __hub` through `hubcmd.New`; docs/HUB-OPS.md). The leaves
(`fault`, `fsx`, `safe`, `proto`, `progress`, `version`, `winps`) depend on nothing internal. Every local `powershell.exe` is
launched with `winps` (or with its environment, `winps.Env`).

| Pattern / principle | Where |
|---|---|
| Plugin / explicit module registry (no magic `init()`) | `app.Modules()`, with duplicate detection |
| Ports and adapters | `transport.Transport`, `gitx.Runner`, `doctor.Deps`, `provision.System`, `provision.KeyDeps`, `dockercli.Runner` |
| Dependency inversion | modules receive `Env`; only `app` creates `SSHExec` |
| Segregated interfaces and optional capabilities | `Transport` without -R (what is forbidden cannot be asked for); `Executor`/`Fetcher`/`*Diagnostics` by type assertion, like `io.WriterTo` |
| Declarative preconditions | `Command.Feature` and `Command.NeedsHub`, enforced by `app.authorize`: a command cannot forget the policy |
| One writer per user file | `Config.Update`; `provision.writeSSHConfig` for `~/.ssh/config` |
| Atomic writes | `fsx.WriteFileAtomic` for `config.json`, `~/.ssh/config`, `known_hosts`; `install` moves the binary in use aside |
| Hub operations with validated inputs | the edge sends no scripts: hub operations validate their arguments and take paths from the hub's layout; anything that ends up in the hub's own PowerShell goes through `safe`; long scripts in `*_hub.go` |
| Tests as a contract | no `-R`, administrators SID, policy, reused PID, PATH without expanding variables |

Deliberate exception: the hub's `sshd_config` is written in place, not atomically, because renaming over it would change the Windows
permissions sshd requires; it is protected by `sshd -t` validation with restoration of the previous configuration.

`Config.Update` is the only way commands write `config.json` (atomic, on the latest copy of the file); they call it when they change
something and always before any long wait (`svc up` saves before opening the tunnels; `watch`'s reactions run separate processes that read the config again), so no late
write overwrites a change made in the meantime. A file that grows past about 400 lines is split by responsibility (like `mailbox`:
`item.go`, `upload.go`, `store.go`; `drop`: `send.go`, `take.go`, `items.go`).

## 4. The mailbox (`drop`): files, folders, text and images

Since the hub cannot push to the edge, both directions go through a store on the hub (`<hub home>/mailbox/`, see `layout`):

```
edge --send--> hub/inbox/    (what the edge sends; the hub picks it up with gitsi take)
edge <--take-- hub/outbox/   (what the hub leaves with gitsi send; the edge pulls it)
```

- **Item** = metadata (id, kind, name, size, sha256, date, origin) + content.
- **Kinds:** file, folder (tar stream, keeps the tree), text, image (clipboard or file).
- **Large items:** split into blocks with sha256, **resumable**, with progress.
- **Direction always started by the edge.** The hub only leaves items in its outbox.

## 5. Policy and audit

`config.Policy` has one switch per feature (`policy.All`): `send`, `take`, `services`, `exec`, `clip`, `gateway`, `agentexec` and
`egress`, all **off by default**. Git (repos and mirrors) needs no switch. Each transfer or opened tunnel writes a line to `~/.gitsi/audit.log` (date, action, item/port, size). It does not
inspect content: it only keeps a record.

## 6. Method

- Decisions in `DECISIONS.md`; planned work in `ROADMAP.md`.
- Tests: `Transport` and `gitx` behind interfaces; fake runners, real temporary bare repos, PowerShell scripts really run over
  temporary folders and, opt-in, a disposable real sshd (`scripts/e2e-ssh.ps1`).
- The hub builds or downloads the release (`gitsi update`); the edge receives the binary with `gitsi update` (scp) with a verified hash.
- Semantic versioning (see D22).
