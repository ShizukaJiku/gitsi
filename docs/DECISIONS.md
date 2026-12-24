# gitsi design decisions

The decisions that shape gitsi, by topic. The principles behind them are in `PHILOSOPHY.md`; the code structure, in
`ARCHITECTURE.md`. A decision that changes is updated in place.

## Model

**D1 - Two roles, and the edge initiates every connection.** One machine is the *hub* (it serves: repos, mailbox, services, execution) and the
other the *edge* (it opens outbound connections). The edge starts every connection and exposes nothing: no `sshd`, no `ssh -R`, no listeners outside
`127.0.0.1`. A machine prepared to become the hub is the exception (D51). The type enforces it: `transport.Transport` has no reverse forwarding API. What the hub may ask for inside a session
the edge opened is D43. The role is a property saved in the
configuration, never detected; the help always says which role the machine has.

**D2 - The hub never initiates anything toward the edge.** Whatever goes from the hub to the edge, the edge *pulls*: the mailbox
(outbox), `watch` notices, approved TCP gateway requests and the commands of an agent session (D43) travel over sessions the edge
opens.

**D3 - Standard pieces.** The transport is the system's `ssh.exe`/`scp.exe` and `git.exe`, behind interfaces. Every connection uses
`ConnectTimeout=10`: a hub that is off fails within seconds.

## Protocol

**D4 - The hub as a service over stdio.** The edge runs `gitsi serve --stdio` on the hub over SSH and they speak a protocol of
versioned frames; there are no extra ports. Each frame travels as a base64 line, because the remote shell (PowerShell 5.1) may alter
a native process's bytes. The greeting announces capabilities (`drop`, `watch`) and hub data (folder layout, version); unknown
fields are ignored. Several handlers share the session through `hub.Mux`.

**D5 - The hub decides its layout and announces it.** The hub computes where its repos, mailbox, jobs and binary live
(`layout.ForHub`) and announces it in the greeting; the edge does not configure hub paths, it discovers them and caches them for 10
minutes. What is announced is validated: those paths end up inside PowerShell commands.

## Security and control

**D6 - Optional features, enabled deliberately.** Whatever moves content or runs something (`send`, `take`, `services`, `exec`, `gateway`,
`clip`, `agentexec`, `egress`) is off on the edge. It is enabled with `gitsi policy set <feature> on` or by answering "y" when gitsi asks at a terminal on first use
(without a terminal, or with `--json`, it does not ask: it fails with the hint). The hub does not require it: there those commands
only move files within its own mailbox. `clip` is the exception: it touches the hub user's clipboard, so the hub requires its own. Each enablement and each transfer is recorded in `~/.gitsi/audit.log` (action, name, size;
never content), which rotates past 1 MiB.

**D7 - Inputs validated before reaching a shell.** Every name, branch or path that ends up in a PowerShell command goes through
`safe` (or through each case's own validation, such as public keys). `watch`'s notices are validated, and their texts are cleaned of
control characters before being shown.

**D8 - Errors with cause and action.** `fault` classifies the typical ssh/scp/git failures (rejected key, changed fingerprint,
network, name that does not resolve, gitsi missing on the hub) without inventing causes, and each category has a stable exit code
(0 ok, 1 generic, 2 usage, 10 configuration, 11 network, 12 authentication, 13 fingerprint, 14 gitsi missing on the hub, 15 feature
disabled, 16 integrity, 17 timeout).

## Mailbox

**D9 - Verified, resumable items.** An item is a file, a folder (tar, gzip-compressed unless it is mostly files that are already compressed) or a text, with end-to-end SHA256; transfers
resume. The hub has two mailboxes, one per direction: the *inbox* receives what the edge sends and the *outbox* keeps what the hub
leaves for the edge. `-exclude` skips entries by name when packing folders.

**D10 - `send` and `take` on both machines.** The same verbs and options on the hub and the edge; each uses the mailbox that fits.
Bare, they use the clipboard: `send` sends what was copied (files or folders from Explorer, an image or a text) and `take` brings the
latest item to the clipboard (a text as text; a file or folder as a path, left in `%LOCALAPPDATA%\gitsi\clipboard\<id>`; an image,
also as an image). With options: `-last`, `-dir`, `-keep`, `-list`, `-show` (view a text without taking it) and `-rm` (discard).
Received items go to `Downloads\gitsi` by default.

**D47 - With several edges the mailbox can be shared, and the hub decides it.** With `mailbox.shared` on the hub, what any machine
sends (`send`, with `-to` to narrow it) is addressed in the outbox: the hub records who sent it, from the identity each edge
session declares (`user@machine`, as `watch` and `agent` use it), and each machine lists, takes and hears of only what is for
it. Taking marks the item for that machine instead of deleting it for all; it goes once every admitted edge and the hub took it,
or by the retention when an admitted edge has a name that cannot be told apart. Uploads that carry a hub command (devstack, move,
doctor) and `send -to hub` stay in the inbox. It is a setting and not the default because where `send` delivers and what `take`
removes are part of the public interface: making it the default is for a major version.

## Features

**D29 - TCP gateway.** The edge offers approved, versioned TCP targets over one outbound session of the Gitsi SSH protocol. That session multiplexes every data connection, each with its own flow-control window, so a connection costs no login and a slow one does not stall the rest. The hub also reports there which devstack targets its listeners use; the edge retires one after a minute without use, so nothing polls the hub with new sessions. The edge resolves and connects to the target. It shares only the target name, consumer and revision with the hub.

**D31 - Build proxy.** During an `up` from the edge, the hub serves an HTTP proxy on loopback, with a password per run, from a session the edge opens and closes; it needs no gateway daemon. The edge offers exact `host:port` targets with the consumer `build`, behind the `gateway` policy, and checks each connection against its applied configuration; here the hub does learn those hosts and ports, because it has to route them. The hub dials every other host. It is a standard proxy that tunnels TLS, so it serves any build tool and reads no content. The edge may keep that session open on its own (`devstack proxy`): while it lives, the hub records the proxy's address in a 0600 file (`proxy/<edge>.json` in the gateway directory) so hub-side builds started by other sessions (`debug`, `follow`) can use it; the connection is still opened by the edge, and the file is the hub's own, never sent anywhere.

For the devstack migration, Nginx `stream` will own the local/DEV switch. Each client keeps a stable endpoint in Nginx. The local route goes directly to the local service and the DEV route goes to a private Gitsi listener on the hub with a single edge target. Nginx applies a route change to new connections. Existing connections keep their destination until they close. Gitsi listeners can be configured as edge-only. Existing two-profile listeners are supported during migration.

The gateway will reuse the existing Gitsi SSH pairing for edge authentication. The hub associates the paired public key with the edge ID. The daemon challenges the edge to sign with that key when it registers its session, which then carries the data connections. This replaces the separately provisioned edge token after both sides upgrade. Gateway opt-in, target authorization and private local administration stay in effect.

D1 and D2 are acceptance criteria for the migration. All gateway data listeners are on the hub. The edge initiates every SSH session and every connection to a target. It opens no network-accessible ports and uses no reverse port forwarding. Its CLI control listener is loopback-only.

**D30 - Compose devstack.** A versioned manifest records selection, startup dependencies, repositories, and environments.
Compose remains the source of container configuration and health checks. A registered project identifies its public assets
by SHA-256. The paired edge can download the verified revision over SSH and request that revision for planning and deployment.
The manifest upload workflow uses the verified mailbox. The hub builds from pinned mirror refs or from an explicit local
working copy. Private configuration stays on the machine that consumes it.

A transition records the running image and effective Compose configuration before a build can move the image tag. Successful
deployments keep one checkpoint per changed repository-backed service in the active environment. Debugging holds the service
at the worktree version and publishes JDWP on hub loopback. A mirror advance leaves a notice while the hold is active.
`follow` applies the current mirror revision and clears that hold. See [DEVSTACK.md](DEVSTACK.md).

**D11 - Repos through a bridge.** The hub keeps one bare repo per project. `share` creates it (with the right branch and owner) and
pushes; `get` brings it (on the hub, it makes the working clone); `sync` pulls and pushes the current branch, without merging. When
the branches diverge the edge's wins only if nothing is lost unseen: the edge replaces the bridge's branch when its own branch had
already contained everything there (its reflog proves it), or after showing the hub's new commits and asking. The push has an
explicit lease and leaves the replaced version in `refs/gitsi/replaced/<branch>/tip` (one per branch). The hub adopts a replaced
branch (`git reset --keep`) when all its commits had been on the bridge (reflog of the tracking ref); it never pushes back what the
edge dropped; `publish` pushes to `origin` (never to the bridge) and leaves the upstream there. It pushes one commit, authored by
the edge's Git user: squash and author reset are done on a commit built aside (`git commit-tree`), so the local branch and the
bridge keep their history and `sync` does not diverge. The base is the shared branch with the fewest commits of difference (the
default one on a tie), or `-base`, and it is remembered. The last publish is noted in the branch's Git configuration. The branch on
origin is replaced with an explicit `--force-with-lease=<ref>:<commit>`, only when everything in it is in the local branch or was
published by gitsi; what this clone did not publish is replaced only after asking. Shared branches (the remote's default one, the
base, `develop`, `release/*`...) get a plain push. Nothing uses `-u` toward the bridge: a plain `git push` does not go to the hub.

**D12 - Services through local tunnels.** `svc` opens `-L` tunnels in the foreground toward the hub's services, always on
`127.0.0.1`. `svc up <name>` adds a well-known service (postgres, redis...) to the catalog on its own. `svc up -docker` asks the hub
which TCP ports its containers publish (`docker ps`, read-only) and opens one tunnel per port on the same local port, without
saving them in the catalog; a port already taken on the edge is reported and skipped.

**D13 - Remote execution.** `connect` opens the hub user's own shell in the edge's terminal, by the way gitsi reaches the hub now
(address or tunnel) and with the same feature as `run` (exec); it needs a terminal. `run` runs on the hub with live output and returns the command's exit code. `run -repo`, from a shared
repo, takes the folder as it is (uncommitted changes and new files, honoring `.gitignore`) to a working clone of the repo on the hub
(`<home>/work/<repo>`) and runs there: the snapshot is built with a temporary index (it touches neither the user's index nor their
branch) and travels in a hidden bridge ref (`refs/gitsi/run`), without touching its branches; the working clone is made equal to the
snapshot on every run and keeps ignored files (`node_modules`, `bin`) for fast builds. `run -repo -get <path>` brings that path of
the working clone to `Downloads\gitsi` when it finishes (also when the command failed): the hub leaves it in its outbox with its own
gitsi and the edge pulls it like `take` (it requires the `take` policy; the path is relative to the clone and cannot leave it).
`job start -repo` does the same as `run -repo` in the background. Each job remembers its folder, and `-repo` does not prepare the
clone while a job is still running in it (it would overwrite it halfway). The clone serves every edge of the repo, so the hub is
asked for the snapshot's commit, not for the last one pushed; it holds a lock file beside the clone while preparing it, a
foreground run's shell holds it while the command runs, and a run or job starts only if the clone still holds its commit. `job get <n|id> <path>` brings, like `-get`, a path of a
finished job's folder (`-cwd` or the `-repo` clone); while the job is still running it refuses, because the folder would be half
written. `job start` starts a detached worker (the same binary), outside the SSH session's process tree, so it survives the
disconnection; the worker and what it starts share a job object on Windows and a process group on Unix, the state lives in files,
and a job counts as running while its worker holds the lock on its `running` file (PID and start time are only read for jobs
started by older versions). `job logs -tail N` asks
only for the end of the log.

**D14 - Status and diagnosis.** `status` is the daily glance: the hub and its version, what waits in the mailbox, the jobs (when
`exec` is on), on the hub what waits in the outbox and since when, the listening edges (on the hub) and the current folder's repo
against the bridge. Each line comes from a read-only probe of the module that knows the data; when the hub does not answer, what
depends on it is not queried and status exits with that error. `check` does everything that changes nothing (tools, network, login,
hub, tunnel, protocol, version) and leaves a report to paste; `check --active` also tests sending and running.

**D15 - Hub notices (`watch`).** The edge opens `gitsi watch` (in a terminal, or in the tray with `-tray`) and the hub sends it
typed notices (new version,
outbox item, finished job, bridge branch that changes). The edge says what it knows when it connects and the hub only notifies the
differences (the first time, a baseline); heartbeat every 30 s and reconnection with growing waits. `gitsi edges` shows who is
listening, on the hub and on its edges. Opt-in reactions (`watch.auto_update`, `watch.auto_take`, `watch.report`, `watch.auto_fetch`, `watch.mirror`; `auto_fetch` only in
the repo where watch runs) run gitsi itself without interactive input; a new version is attempted only once and, once installed,
watch restarts with it. Full design in `WATCH.md`.

**D28 - Origin mirrors (`mirror`).** The edge keeps origin branches the hub must follow mirrored on the bridge, in hidden refs
(`refs/gitsi/mirror/<branch>`) apart from the shared branches. Only the edge decides what is followed (`mirror add`, `-list` after
showing it); origin URLs are https, ssh or `user@host:path`, and git toward the origin may only use https and ssh and never asks
anything. No policy: moving content to the bridge through git needs none, and `watch.mirror` (off by default) runs the cycle
inside watch every 10 minutes. A cycle pushes only the branches whose tip moved, with an explicit lease, and a repo that fails
does not stop the others; it ends by sending the hub its whole state (`KindMirror`), which `mirror ls` shows on the hub, STALE
after 30 minutes without a cycle. Hub working clones see the mirrors as `mirror/<branch>`. Full design in `MIRROR.md`.

**D26 - Shared clipboard.** With the `clip` policy on both machines, `watch` shares the clipboard: a hotkey
(`clip.hotkey`, Ctrl+Shift+Alt+C) sends what is copied, or every copy with `clip.auto`, and what arrives is written to the clipboard.
It travels inside the watch session (frames both ways) to a single slot on the hub that each copy replaces and that expires after
10 minutes; only what is copied while watch runs is delivered, and each side applies its own `clip.max_size_mb`. On the hub, `watch`
runs in the user's session (sshd sessions and services cannot reach the clipboard) and may start on logon (`-autostart`); on the
edge it is always started by hand, in a terminal or in the tray. Hotkey, change listener, text and tray use the Windows API through
`syscall`, and so do images and files. Auto mode skips this process's own writes and copies marked private by password managers.
Full design in `CLIP.md`.

**D27 - The tray menu runs gitsi itself.** For whoever prefers not to type commands, `watch -tray` offers the daily part of gitsi
in its menu: mailbox, repos' working folders, services, jobs, edges, settings and features. Each entry runs the same binary as a
child (`gitsi take -clip <id>`, `gitsi repo sync` in the folder) without interactive input, instead of calling the modules: the
same policies, audit and messages, and `watchcmd` depends on no other module. The one exception is the mailbox list, which the
menu reads in its own process through `internal/mailview` (a leaf package `take` shares, with the same take-policy gate), typed
and without a child: it is the only list worth sharing code for, and a leaf package keeps the rule that no module imports
another. Lists come from caches read in the background (`--json` for the rest), so the menu opens at once. Turning a policy on
from the menu explains it, asks with No as the default and goes through `gitsi policy set`. Tunnels opened from the menu live in a job object and close with it. To list working folders, `repo share`,
`repo get` and `repo sync` record them in `~/.gitsi/workdirs.json` (at most 50, missing ones forgotten). The menu is native (Win32
through `syscall`, submenus, glyphs, dark mode); the icon, the glyphs and the executable's icon are drawn in code. Details in
`TRAY.md`.

**D16 - The hub's Docker with the official client.** The hub publishes `docker.exe` and the `compose` and `buildx` plugins. `gitsi
docker` (it requires `exec`) downloads them verifying their SHA256, adds their folder to the account's PATH and creates the
`gitsi-hub` context (`host=ssh://<alias>`): Docker talks over SSH on its own and gitsi stays out of that traffic. The PATH is edited
in the registry without expanding `%VARIABLES%` or duplicating entries.

## Machines

**D17 - Provisioning.** `setup hub` (administrator) installs and hardens OpenSSH (key only, only the given user, local forwarding
only), limits the firewall to the edges' addresses, registers the key and sets PowerShell as the SSH shell; it validates with `sshd -t`
and, on failure, restores the previous configuration. `-dry-run` shows the plan. It adds an edge and never drops another: `setup hub rm`
does that. `config.edges` says whose each key and address is; `authorized_keys` and the firewall rule stay the ones that decide who
gets in. `-host` makes the command harmless on the wrong machine. Rules of others that open the port are reported, not changed.
`setup edge` creates the key, writes the `~/.ssh/config` block, pins the hub's fingerprint when given, and in a terminal waits for the
hub to admit it; on a hub it asks first. `setup key` (Windows hubs only for now: it edits the hub's key file with PowerShell) changes the edge's key without cutting access at any
moment.

**D18 - Updates from the hub.** On the hub, `gitsi update` installs the latest GitHub release, checked against the release's
`SHA256SUMS.txt`, and publishes it; only when the user runs it, and never over a local build that is newer or of the same version. The edge never goes to GitHub:
it may have no way out to it, and one source keeps both machines on the same version.
The hub publishes its binary (`gitsi update -publish`, which also publishes the docker client); the
edge downloads it with `gitsi update`, verifies the SHA256 and puts it in place, moving the current one aside (it may be in use).
Publishing does not fail with the hub's binary in use either. The build keeps the symbol table and uses `-trimpath`: a stripped
binary is harder to inspect, and some endpoint protection products quarantine stripped Go executables.
Since 2.0 the hub keeps one gitsi per system and processor in `<home>/bin/<os>-<arch>/` (its own, plus any given as files to
`update -publish`, placed by their header) and an edge asks for its own with `update.binary`; `<home>/gitsi.exe` stays where
1.x edges look for it, so they can still update from a 2.0 hub.

**D19 - Retention: nothing piles up.** Mailbox items and finished or lost jobs on the hub, after 14 days (a job of an earlier version without an `exit` file stays: whether it runs cannot be told); a `run -repo` working clone nobody used, after 30 days, with its build output; partial downloads and `take -clip`
copies on the receiving machine, after 7; the mailbox a change of hub set aside, after 7, unless it may hold what no other machine has; the hub's clipboard slot, after 10 minutes; an edge's mirror report on the hub, after 14 days
without a cycle, and on the edge the local copy of a mirror no longer followed, with `gitsi clean`; `watch.log` (the tray) and `audit.log`
rotate past 1 MiB. No background processes: cleanup is triggered by use (at most once an hour on the hub)
and `gitsi clean [-dry-run]` applies it on the spot.

**D20 - Files without half states.** `config.json`, `~/.ssh/config` and `known_hosts` are written atomically (temporary file and
rename), each from a single place in the code. The exception is `sshd_config`, written in place to keep its permissions and
protected by `sshd -t` with restoration.

## Shape of the CLI and the project

**D21 - One way to do each thing.** Groups for flows with several steps (`setup`, `repo`, `svc`, `job`) and top-level commands for
the rest; the daily ones (`send`, `take`, `share`, `sync`, `publish`) are named without a group. Each help summary fits in half a
line; option details come from `gitsi <command> -h`.

**D22 - Semantic versioning.** From 1.0.0 on, gitsi follows semantic versioning: the command line, the exit codes, the
configuration file and the hub <-> edge protocol are the public interface. A breaking change bumps the major version; additions
bump the minor one and fixes the patch one. Hub and edge should run the same version (`gitsi status` shows both and `gitsi update`
aligns them).

**D23 - Tests.** Everything that touches the system is injectable. PowerShell scripts are tested by really running them over
temporary folders and registry keys; `scripts/e2e-ssh.ps1` tests against a disposable real sshd and `scripts/race.ps1` runs the race
detector in a Linux container. CI runs the full suite on Windows and the race detector on Linux.

**D24 - List numbers instead of ids.** `take -list` and `job ls` number what they show (`[1]`, `[2]`...; the mailbox from oldest to
newest, jobs by start time) and wherever an item or a job is asked for, that number or the id works. A number of 1 to 3 digits is
never an id: ids have 8 or 16 hexadecimal characters. A mailbox item's number is given by the hub when it is stored and does not
change while the item lives, nor is it given again after it goes: another machine taking an item between `take -list` and
`take -rm 2` cannot make the 2 reach a different one. Since 5.4.0 the edge
keeps the last `job ls` it showed: a number is the job it was there, for an hour, although the hub deleted an older one since.

**D25 - Completion resolved by the binary.** `gitsi setup completion` leaves a fixed block in the PowerShell profile that, on each
Tab, asks `gitsi __complete`; completion thus follows the installed version without touching the profile again. Each command
declares its options (`Command.Flags`, which a test compares with its FlagSet) and, optionally, the values it proposes
(`Command.Complete`: services, repos, config keys). Whatever must be asked of the hub has a short deadline: when it does not arrive,
nothing is proposed. gitsi does not change the execution policy: when it does not allow loading the profile, gitsi says so.

**D32 - The edge asks the hub's gitsi (`gitsi __hub`).** Since 2.0 the edge sends no PowerShell to do gitsi's own work: it runs one
hidden command on the hub with a versioned JSON request, and the hub validates it and runs the operation in Go (`docs/HUB-OPS.md`).
The policy is demanded on the edge, which is where the user decides; the hub demands the hub role and validates its inputs. The
hub announces its system and `hub-ops` version in the greeting, so an edge 2.0 against an older hub stops before running anything.
It breaks the pairing (edge 2.0 needs hub 2.0) and that is why it is 2.0.0. The `update` hash query stays frozen so a 1.x edge can
still update from a 2.0 hub; `<home>/gitsi.exe` stays for them.

**D33 - The configuration changes under a lock.** Every read-modify-write of `config.json` takes `fsx.Lock` and decides with the
file read under it, never after network work; `update` takes its own lock and a second one stops at once.

**D34 - Recovery and network parameters.** When the transport drops, the gateway reconnects; it does not resume the streams in
flight (each ends and its client retries), and an operation with effects is never repeated on its own: the edge asks the hub for its
state first. A network parameter that changes a format (frame size, credit window) is a protocol change: it changes only with a
capability both sides announced, never as a constant edited on one side.

**D35 - Quick operations and short sessions share the sessions of `watch`.** Win32-OpenSSH has no ControlMaster, so every command
started an ssh (connect, authenticate, start PowerShell: hundreds of ms on a LAN, seconds through a tunnel). While `watch` runs, it
keeps two more `gitsi serve --stdio` sessions and listens on `127.0.0.1` (random port; `~/.gitsi/ops/endpoint.json` holds port and
key). In the one with the capability `ops/1`, a command whose operation is marked `Quick` (lists and statuses: `repo.list`,
`jobs.list`, `services.docker-ps`, `devstack.status|registered`) hands its `__hub` request to that relay, and the hub runs the same
`hubop.Serve` and the same lookup (role check included). The other, with the capability `session/1`, carries whole sessions: after
a `KindSession` frame it becomes a stream link (the gateway's streams, with their flow control), and each stream is a fresh serve
loop with the same greeting and handlers of its own, never another carrier. Commands that use a session briefly take it from there
(`Env.DialHub`: the mailbox of `send`, `take` and `status`, and the hub's greeting for its version and layout); transfers come along,
since the flow control keeps one from stalling the rest. What lasts as long as a terminal (`watch` itself, an agent session, the
gateway) and what diagnoses the ssh path (`doctor`, `check`, `setup`) keeps its own ssh, so its life never depends on another
process. Rules: nothing is exposed (the hub never connects to the edge and never opens a stream; the listener is loopback only); the
key never crosses the socket (the relay proves it knows it before the CLI sends the request, and the request carries an HMAC), so a
stale file whose port another process took gets nothing; at most 8 operations at once and one more goes through ssh; a command that
is interrupted cancels its operation on the hub or ends its session; whatever has effects or is long among operations (`up`, `plan`,
jobs) keeps its own ssh. The edge's policy is still checked by `CallHub` before anything. Without `watch`, with another hub, with a
watch older than sessions (its endpoint does not say `sessions`), without a session or over the limit, nothing was forwarded and the
call goes through ssh as before; so does an operation or a session asked for once the hub's gitsi or its configuration changed on
disk since the serve loop that would answer it started (it would use the old version and layout); that operations session ends when
the ones it is running do, and `watch` opens another. Once the hub may have seen an operation, a failure
is an unanswered call and is never repeated, and
a session falls back only while it has not been greeted. `gitsi -v` says when a call or a session went through `watch`; the hub's
own trace of a carried session (`[hub]` lines) is not shown.

## Uninstall

`gitsi uninstall` removes what gitsi put on the machine where it runs, after listing it and asking. It never deletes what holds the
user's work (repos, git remotes, received files, Docker resources) or what it cannot prove is its own (custom keys,
`authorized_keys` lines without the `gitsi` comment it gives the keys it generates). On a hub it restores `sshd_config` and leaves `sshd` stopped: the earlier configuration may accept passwords.
Devstack targets are checked only by built-in protocol checks: a manifest cannot make the edge run a command.

**D36 - Debugging from an edge sends a patch, not a script.** `devstack debug` on an edge computes, with a private git index, the commit where its history meets the hub's mirror and a `git diff --binary` from it, sends it through the mailbox (feature `send`, 32 MiB) and calls the hub operation `devstack.develop` (feature `exec`) with names and a commit, never paths or commands. The hub recreates that commit from its mirror in `patches/<edge>/<repo>`, applies the patch there, builds a snapshot and deploys; if the commit is not in the mirror it says to rebase or push. The tunnel to the debugger is an ordinary `-L` from the edge to the hub's loopback port. One operation per project at a time (the workspace lock, which now names its holder). Uses are audited.

**D37 - Notices from hub operations are notes for one edge.** An operation that finishes something an edge asked for leaves a short-lived note in a spool folder addressed to that edge; each of its watch sessions sends what was posted after the session started. The tray notification is the opt-in reaction `watch.notify`; the terminal line is always printed. The hub never reaches the edge: the edge's own session carries it.

**D38 - The manifest is split by convention and merged by Compose; destinations are sugar.** `devstack.d/**/*.yml` is discovered by `Read` itself (no manifest key, so every caller sees it) and merged by `docker compose -f` with the manifest, because Compose already defines the merge and `include:` would drop `x-devstack`. `destinations` is expanded in Go right after decoding into the component, route and targets the rest of Gitsi already understands, then dropped; a name declared both ways is an error, so there is one way to say each thing.

**D39 - One lifecycle for a remote destination: each machine keeps its own keys, a stale registration is a warning, `up` is `doctor` plus apply.** A variable is stored only by the machine that reads it (the manifest says which: edge, hub or both); `import` on the hub refuses a key only the edge reads without writing anything. Amended the same day: an edge may send the hub's keys over the session it opens (`devstack.setvalues`, `exec`, audited, hub asked first), because making the user hop between machines for every key cost more than it protected; the hub still never initiates anything. A hub folder that changed after `register` is reported with the command to run, never registered silently, because that would change what runs without anyone asking. `doctor` is the read-only form of the checks `up` runs first, and on an edge `up` prints the same report instead of the first error, so there is one way to find a problem. A bind-mount source that does not exist, and a destination without consumers, are warnings: Docker may create the first on purpose.

**D41 - The devstack commands answer one question each, with one way of showing it.** `plan` says how the pieces connect and what each needs; `doctor` says what is missing or wrong, grouped by machine, one line per key; `up` and `status` say what was applied, grouped, and `up` shows its progress as Compose-style phase rows (a console rewrites the active row with a live timer, a log writes one line per phase, ASCII only because PowerShell 5.1 mangles UTF-8). A remote `up` renders the same rows from the hub's stage events, so the edge sees what a local `up` shows; the engine gained one optional `Stage` hook on the single seam every stage passes through, and the plain string reports stay for everything that does not set it. One small renderer (aligned columns, titled and counted sections, a single "+N" truncation) backs the listings, so they read the same and no command repeats another's output; `inspect`, `routes`, the one-line statuses keep their own shape. What to put in a value is data the manifest carries (`dependencies.<name>.keys`, plus an automatic line for the address variable), shown by `doctor` and written as `.env` comments by `config template --format env`; the user still sets only real DEV values and the manifest builds `gateway:port`. The retain step that keeps an old image for rollback skips one already pruned instead of blocking the deployment that replaces it, because what is gone cannot be restored anyway.

**D40 - A new need is data, not a type: dependencies, providers and checks.** `dependencies` is expanded in Go, like `destinations`, into the component, route, targets and per-profile bindings the rest of Gitsi already understands, so the engine did not grow a concept: one declaration per fact (port, name, consumers, protocol, required keys are derived, and any can still be written to override). The variables a remote dependency gives its consumers are generated as a Compose override in the work directory (JSON, which Compose reads as YAML), included in the deployment fingerprint, and shown by `devstack config generated`; `{KEY}` becomes `${KEY:-}`, so the manifest never holds a value. A target the edge answers itself names a provider; the manifest carries only the name, and the command lives in the edge's own `config.json` (`gitsi provider add`, `gateway` feature, no shell), so the hub never sends something the edge runs. The reply is the command's raw stdout, because that covers every case seen with the least contract. A protocol check is `tls`/`send`/`expect`; the old kinds are table entries over those fields, so a new protocol needs no code. Errors that name a variable carry it (`KeyError`); `doctor` reads text only for errors that are not ours.

**D42 - A failed up explains itself and can be kept; speed that changes order is opt-in.** The error names the cause, what the service was given and where the log is, so it is understood without reading containers by hand. Rolling back stays the default: keeping is `--keep-on-failure`, which holds the transaction open, so going back is still one `stop` away. Starting services in parallel changes what "ready" means between them, so a project declares it (`parallel`, `starts_after`). A value pointing outside the stack is a warning, not a block: only the author knows whether it is meant.

**D43 - An agent session is the one way the hub asks the edge to run something, and opening it is the consent.** An agent that works on the hub needs, now and then, what only the edge has, and its user was copying commands and output between both. The edge's owner opens a session by hand, in a terminal, with the feature on (`gitsi agent open`, feature `agentexec`); while it stays open the hub's requests travel through it, each command is a new process with the owner's rights, and everything it starts ends with it. One consent per session, because asking for each command by default trains the owner to say yes without reading; asking for each one is an option of the session (`-ask`). What limits it: it is never started on its own, it is visible (every command and its output), it closes after a while without use, closing it stops what was running, and the edge records each command, because another machine wrote it: the first 500 characters, and of a longer one also its length and the SHA-256 of the whole, so it can be matched with a script kept elsewhere. Accepted: while it is open, any process of the hub's user can do on the edge what its owner can. `watch` still carries no commands.

**D44 - An agent on the edge goes out through the hub only toward what the hub lists; everything else goes out from the edge.** `gitsi agent chat` gives the agent a proxy on the edge's loopback that chooses by destination. What an agent starts (git, MCP servers) inherits the proxy, so sending everything through the hub would take from it what only the edge reaches. The hub keeps the list, empty at first, and checks it on every connection, because it is the hub that dials: it never becomes an open way out. It is a separate feature from D43 (`egress`): enabling one does not enable the other.

**D45 - `gitsi setup move` only copies.** It takes what the hub holds to a machine that is a hub of its own, or will be, and overwrites no branch there: what is different is set aside. It can be repeated while the hub of now goes on working. Changing which machine is the hub is another thing, with its own command (D54).

**D46 - An address says where to look for the hub; its host key says who it is.** A portable hub answers on a different address on each network, so the edge keeps a list and, before each connection, checks that the current one answers. It changes only to an address that presents the key `known_hosts` already has for that hub: a new address is never trusted because it answered. The edge asks and the hub does not announce itself, so nothing new listens on either side.

**D48 - Away from the hub's network, the edge reaches it through a tunnel that the edge names and the hub's key vouches for.** The hub listens on no new port: a tunnel that the user hosts (`hub.tunnel_host`, and the command OpenSSH runs to get there, `hub.tunnel_command`) is used only when no address of D46 answers. ssh then names the hub's key by its address (`HostKeyAlias`) and requires it (`StrictHostKeyChecking yes`): anyone can stand behind a tunnel's name, so it never pins a key on its own: pairing happens on the hub's own network, or away from it with the fingerprint the hub showed (`setup edge -tunnel ... -hostkey`), checked against the key read through the tunnel before anything is saved. The way that worked is remembered for 10 minutes so a command away from home does not wait for the LAN first (`watch` asks every 5 minutes and moves its sessions back off the tunnel once the hub's network answers), and the `~/.ssh/config` block follows it so git reaches the hub the same way. An address only says where to look: a direct run that meets another key or no ssh there (another machine on the same address, away from home) remembers the tunnel instead, and a run that fails through the tunnel makes the next connection ask the addresses again. gitsi does not choose the tunnel: any command that turns stdin and stdout into a connection to the hub's sshd serves (D49 ships one; setting it up: `TUNNEL.md`).

**D49 - gitsi carries ssh through a WebSocket tunnel itself, so an edge installs nothing else.** The machines that most need the tunnel, laptops on a company network or a VPN that hides the hub's network, are often the ones where nothing can be installed. `gitsi tunnel-proxy %h` is a `ProxyCommand` like any other (`hub.tunnel_command` stays open to any client): TLS to the host, verified with the system's certificates, a WebSocket upgrade with the access service token in its headers, and the bytes in binary frames. It uses the standard library only, and ssh still encrypts and checks the hub's key inside it. The token lives in `~/.gitsi/tunnel-token.json`, readable only by the user and read from stdin by `setup tunnel-token`. It is never in `config.json`, which `gitsi config` prints, nor in an environment variable every process can read, although cloudflared's variables are accepted when there is no file.

**D50 - A machine is an identity it keeps, and an alias is what the user calls it.** `user@machine` changes when Windows renames the user or the machine, an address changes with the network and may be another machine's on the next one, and a key changes with `setup key`. So each machine creates a random identity once (`~/.gitsi/machine-id`) and declares it, as it already declared its name. The hub keeps the register (`<hub home>/machines`), part of its state: the current name, the earlier ones, which still find the machine, and the alias. Commands resolve an alias on the hub, so an edge keeps no copy that can go stale, and what is stored (mailbox items, reports) goes on naming `user@machine`. Two installations with the same `user@machine` (Windows and its WSL, with the same user) count as one that was installed again, so the last one to speak is the machine. The identity is not a credential and is not signed: ssh decides who enters, and an edge that enters can already run commands on the hub. "hub" is never an alias: it always means the hub, whichever machine that is.

**D51 - A machine that may become the hub is prepared beforehand, once, and opens its SSH server then.** Changing hubs must be quick and need no administrator, so what does need one (sshd, the firewall, the other machines' keys) is done before, by `setup hub -reserve` on the edge itself. The list of who enters comes from the hub, which already decided it, and nobody else is added. It breaks no trust limit: every edge can already run commands on the hub, and the hub enters the reserve. The keys work from that day and not only after the change, because entering another edge is useful on its own. What is prepared is checked from outside: the hub logs in, and the reserve's tunnel must present the reserve's own host key, so a tunnel that leads elsewhere is never saved. sshd starts with Windows only once it is hardened, validated and running, so a preparation that fails halfway leaves nothing open. `-off` undoes it with the steps of `uninstall`, and it does so with the hub off too: closing comes first, and telling the hub can be repeated. `gitsi check` there looks at what the preparation left, since it is needed the day the hub is lost. Accepted: the reserve asks and is not told, so an edge removed on the hub enters it until the command runs again. Because of that, a move by agreement is refused while the reserve admits somebody the hub does not, and `-force`, which has nobody to ask, says who enters.

**D52 - The hub introduces the machines that may replace it, and each edge keeps them before it needs them.** When the hub is off there is nobody to ask, so an edge learns beforehand where the next one is and which host key it has. The hub introduces only a machine it logged in to with that key, and the edge stores the list, prints every change and audits it: this is where a hub makes its edges trust another machine, so it is never silent, least of all when a host key changes. The list comes inside the session the edge opened, so nothing new listens. It carries data, never a command: the way through a tunnel stays the edge's own (D48), and only the host changes. Accepted: an edge that uses the reserve's tunnel presents its access token to a host the hub named, so whoever controls the hub could collect it; that token only opens the way to an ssh server, which still asks for a key.

**D53 - Each change of hub has a number, and an edge follows only a later one, to a machine that proves it.** The machine that was the hub answers any edge with where the hub is now, both to the greeting and to `__hub`; when it does not answer, or when the machine it names cannot be used, the edge asks the reserves it was introduced to (D52). The answer is never enough by itself: the edge first checks the host key, then that the machine says it is the hub with that identity and that term. A machine paired as an edge greets nobody as a hub, whether or not it knows where the hub is. So neither a machine that was off during the change, nor a reserve nobody promoted, nor somebody else's machine with the same address takes the edges. Two hubs with the same term are not settled by gitsi: the edge stays where it was and says so. The edge changes only where the hub is; its login key, its alias for git and its way through a tunnel stay its own, and it keeps the addresses it knew of each hub (`hub_addresses`, by host key) for when that one is the hub again. The command that found out is not run again: it may have done part of its work. The clones follow through a rule of git's own (`url.<new>.insteadOf <old>`) in the user's git configuration, because gitsi does not know where they are and `git push` must work without it; pairing by hand points those rules to that hub, and `gitsi uninstall` removes them. Rejected: moving the hub's address from one machine to another (it does not cross networks), and an election (with two or three machines that sleep there is no majority). Accepted: `run`, `connect` and `docker` see a change up to 10 minutes later when no `watch` runs on that edge, since they trust the layout they have cached.

**D54 - `gitsi move here` runs on the machine that will be the hub, and the hub does it.** The hub copies what that machine lacks while it works, closes its SSH server, copies the last and hands over. Closing SSH is the only pause that stops everything at once: `run`, `connect`, Docker and `git push` never pass through gitsi. It refuses before that when a job, a command or a deployment is running. The hub saves that it ceded before it tells the other machine, so a cut leaves no hub for a moment and never two; the other machine asks, learns that it is the one, and finishes with any command. The work is done by a process of its own, since closing SSH ends the session that asked for it, and another process opens SSH again when that one ends for whatever reason. The start of sshd with Windows is not changed, so a restart opens it too. Until it rules, a machine keeps the copy next to the real folders (`repos.reserve`, `devstack.reserve`, `gateway.reserve`), and the one that was the hub renames its own to those: it is then an up-to-date reserve, going back copies only what changed, and a push from an edge that has not followed fails instead of landing where nobody looks. A repo or a project the hub no longer has is renamed `.before-<date>` there, not deleted. What follows ceding (stopping the stack, renaming the folders, using the new hub) is written down before it starts, so when it is cut, or a folder is in use, any later command of that machine ends it. An edge known by its name that never showed a gitsi able to follow the hub stops the move, because it would be left behind. What waits in the mailbox is addressed again in the last copy, because "hub" means another machine there: what waited for the machine that leaves is for that edge, and what was for the new hub is for the hub. A mailbox that is not shared has no names, so the two boxes swap; with more edges, what was left for any of them stays for them. What Docker holds: D57.

**D55 - The copy on a reserve follows the hub exactly, every 15 minutes, and a watch session starts it.** The hub has no process that lasts, and gitsi installs no service: the heartbeat of any edge that runs `gitsi watch` starts the copy as a process of its own, one at a time, and never during a move. Without an edge listening nothing changes much, and nothing is copied. It is the first half of `move here`, so what is tested is what is used. It is a replica: a branch the hub deleted is deleted there too, only at the commit seen, and one it rewrote is replaced by the push itself, so it is never missing; both leave the commit there was in the audit (git keeps it for two weeks at least), and private files are replaced without keeping the ones before, because at this pace those would pile up. A private file or a certificate the hub no longer has is set aside, in one folder a day: a certificate that is not trusted any more must not be again when that machine becomes the hub. The allowed hosts are replaced and not added to, so one that was removed does not come back when that machine becomes the hub. The hub checks the host key the reserve was introduced with before each copy, because it sends private values to an address. The reserve keeps the term of the last hub that copied there and takes no copy of an earlier one: a hub that was replaced and does not know it yet would undo the copy. A hub whose repos folder is missing copies nothing: a disk that is not there must not empty the copy. A failed copy is not a notice: a reserve is often off. `gitsi status` says its age on both machines, since the reserve is where it matters when the hub is lost. Accepted: the waiting mailbox items are not copied, as they could be delivered twice; and a file deleted from a private folder stays in the copy.

**D56 - A lost hub is replaced by a person, and when it comes back it stands down by itself.** `gitsi move here -force` works only when the hub does not answer and there is a complete copy; a hub whose SSH answers but not its gitsi must be turned off first. When the hub had moved to a machine this one never used, that machine is the one that must not answer, and when nothing here can tell, it is refused. Its term follows the latest one this machine knows, also when it knows it only from a copy, and a machine paired with another hub does not offer the copy of the earlier one. No machine takes over on its own: with two or three machines, one cut off from the network cannot tell that from a hub that died. The lost hub handed nothing over, so for a while there may be two. The one with the earlier term gives way as soon as either sees the other, which the periodic copy does in both directions; and it believes nobody's word: it logs in to a reserve it already knew and reads there the later term. Before it becomes a copy, which follows the new hub exactly, it sets aside each repo and project that is different there, and its mailbox. It compares commits and does not try to tell who is ahead, so it may set aside something that is only older: that costs disk, and the opposite would lose work. Nothing is merged: choosing between two versions of a branch is the user's decision. The mailbox items that a move cut halfway had already brought are set aside, and said, on the machine that takes over: the lost hub may hold them too, and they would be delivered twice. Accepted: a push that reaches the old hub in the seconds between comparing and standing down is only in the audit; two machines forced without seeing each other hold the same term, and then the copy fails and says that a person must choose.

**D57 - The hub takes its devstack along by its images, not by its volumes.** `gitsi move here` copies, while the hub works, the images its running devstack containers use and the other machine lacks, with the record of their builds; after handing over, the old hub stops those containers and the new one runs `devstack up` with what was applied. An image built on another machine would be built again, because its record covers where the tools of the machine are; a brought one serves while the sources, the recipe and the variables the recipe names are the same. The commits deployed go with every copy to a reserve, also the periodic one, and the next `devstack up` there keeps them: a machine that was the hub before has older ones of its own, and one that never was would take the tip of each branch. A version of `devstack debug` or of a worktree does not go, and that is said. The containers stop only after the hub handed over, so a move that fails leaves them running. Volumes start empty: a database or a queue copied while something writes to it may not open, and stopping it for the copy would make the pause as long as its data. The project gateway starts empty too, with a new key, and an edge pairs with it again when it opens its destinations; that is why a stack that uses an edge's destinations is started from that edge. Without Docker running on the new machine the move is refused before anything changes; stopping the stack is the way to move without it. It is also refused while the `docker` of either machine is another one's, as `gitsi docker` leaves it. Accepted: the images go in one stream that starts over when it is cut, and layers the other machine already has go again; what containers of a restart policy `always` do when the old hub restarts is left to Docker; `-force` brings no images, since the lost hub cannot send them.

**D58 - `gitsi connect <machine>` goes straight to a machine prepared to be the hub.** That preparation already leaves its SSH server on for the hub and the other edges (D51), so nothing new is opened, and which one is the hub at the moment does not matter. The edge uses the address, the tunnel and the host key it keeps from the hub, so it works with the hub off; it asks the hub only about a machine it does not know. The key is checked before each connection, because on another network the same address may belong to somebody else; then the tunnel is tried. Going there does not change the way to the hub that the edge remembers. It is the same permission as `gitsi connect` without a machine (`exec`). Rejected: a jump through the hub, which needs it on and is one more place where the session passes; and a shell on an edge that accepts no connections, for which `agent run` is the way.

**D59 - What is sent without a hub waits on the edge.** When the hub does not answer, `gitsi send` keeps a copy of the content in `~/.gitsi/unsent`, with the same format as the mailbox, and says that it was not sent yet; the command succeeds, since nothing is left for the user to repeat. Only silence is waited for: another host key, a refused login or a hub without a mailbox fail as before, because time does not fix them. It is sent by the next `send`, by `gitsi send -queued` or by a running `watch`, one process at a time, and each item is removed only once the hub has it. What the hub refuses, or is damaged here, stays and does not stop the rest; sending the same content again replaces what waited, with its recipients; `watch` tries it again every 10 minutes. The hub it goes to is the one of that moment, so it follows a hub that moved, and a machine that became the hub leaves it for the edges, what was for the hub for the one that was it. Only `send` waits: `run`, `job` and `connect` need their answer now. Accepted: a script must read the output to tell sent from kept; a recipient the hub does not know is only found out when it is sent; a transfer cut half way fails as before, and repeating it resumes; what waits does not expire, and `gitsi status` shows it.

**D60 - Versions: the same one everywhere is what is tested, and one major back still works.** A hub and an edge of the same major version, or of the one before, speak with the commands both have; a command the other lacks fails and says to update. The hub is updated first, since the edges take their gitsi from it. A new field of the protocol or of an answer is optional, and removing one or changing what it means needs a major version and a line in the changelog. The format number of `config.json` goes up only when an older gitsi would do harm by reading the file; gitsi keeps the top-level settings it does not know when it saves, so going back a version and returning loses nothing from 5.0 on (an earlier one deletes them). A command or option that is to go is hidden one major before. A machine must not go back to 4.x during a change of hub: only 5.0 can end it. Accepted: this is a promise for a project with one maintainer, so only the pairs in `RELEASE-CHECK.md` are tried on real machines.

**D61 - What stays open changes version by itself only when it cuts nothing.** `gitsi update` replaces the file; the processes that were running keep the old one. `watch` and `agent open` see it, finish what they are doing and end asking gitsi to run the same command again; on Linux and macOS the new version takes the same process; on Windows the first process starts each version in turn, so there are never more than two, and ends it if it is ended itself. Nobody may be looking then, so the new version waits for a hub that does not answer yet, within the limits of the session (`-idle`, which starts again and which any command of the hub extends anyway, and the policy), and follows it if it is another machine now; a hub that a person paired by hand meanwhile is not that (`setup edge` leaves another `pairing` in the configuration, which following keeps), and the session closes. The consent of an agent session is that of its terminal, which stays open, and whoever replaces the executable already is the edge's user. The window of `devstack up` or `connect` and `devstack proxy` only say that there is a new version: opening the destinations again takes up to a minute, and services or builds would lose them meanwhile. Running gateways (`gateway up`) are left alone for the same reason; the hub's own changes at the next `up`.
