# gitsi

[![CI](https://github.com/ShizukaJiku/gitsi/actions/workflows/ci.yml/badge.svg)](https://github.com/ShizukaJiku/gitsi/actions/workflows/ci.yml)
[![License: AGPL-3.0](https://img.shields.io/badge/license-AGPL--3.0-blue.svg)](LICENSE)

A single Go binary that connects two machines with a deliberate asymmetry: a **hub** that *serves* and an **edge** that *initiates connections*. Git repos, files, clipboard, services and remote execution, always started by the edge, over plain SSH.

```
   EDGE (starts SSH)                           HUB (serves)
   gitsi / ssh / git   ---- SSH, started by the edge ---->   sshd (key only) + gitsi
   127.0.0.1:5432      <---- local tunnel (-L) -----------   services (Docker, databases, ...)
   gitsi take          <---- the edge pulls it -----------   mailbox (outbox)
```

## Why
- **Outbound from the edge.** The edge starts every connection and opens nothing: no `ssh -R`, no server on the edge. At most it
  listens on `127.0.0.1`. The one exception is an edge you prepare to replace the hub (`gitsi setup hub -reserve`): it runs an SSH
  server for the hub and the other edges, until `gitsi setup hub -reserve -off`.
- **The hub never initiates toward the edge.** Whatever goes from the hub to the edge, the edge *pulls* (mailbox). The hub runs
  commands on the edge only inside an agent session the edge's owner opens by hand (`gitsi agent open`) and keeps open in a terminal.
- **Explicit opt-in.** Mailbox, services, remote execution and everything for agents come disabled; they are enabled with `gitsi policy set <feature> on`
  and audited.
- **Standard pieces.** It uses the system's `ssh`, `scp` and `git`; no agents or daemons of its own, no third-party Go modules.
- **Content-agnostic, with integrity.** It does not judge what you share; it verifies SHA256 end to end and resumes transfers.

See the [TCP gateway guide](docs/GATEWAY.md) and the [project philosophy](docs/PHILOSOPHY.md).

## Vocabulary
| Term | Meaning |
|---|---|
| **hub** | The machine that serves: it keeps the repo *bridge*, the mailbox and the services. |
| **edge** | The machine that starts every connection and selectively supplies gateway targets. |
| **bridge** | One bare repo per project on the hub; on the edge it is the `hub` remote. |
| **origin** | The usual target repo (e.g. GitHub). `publish` pushes to `origin`, never to the bridge. |

## Windows requirements
- Windows 10/11 on both machines, with Windows PowerShell 5.1 (included) and the OpenSSH client (included).
- The hub needs administrator rights for `gitsi setup hub` (it installs and hardens OpenSSH Server), `setup hub rm` and `uninstall`,
  and so does an edge prepared to replace it (`setup hub -reserve`). Nothing else does.
- [Git for Windows](https://git-scm.com/download/win) on both machines for the repo features.
- Optional: Docker Desktop on the hub for `gitsi docker` and `gitsi svc up -docker`.
- The edge must reach the hub's SSH port (same LAN, VPN or any routed network).

## Install

One line, without administrator rights. On Windows, in PowerShell:

```powershell
irm https://github.com/ShizukaJiku/gitsi/releases/latest/download/install.ps1 | iex
```

On Linux and macOS:

```sh
curl -fsSL https://github.com/ShizukaJiku/gitsi/releases/latest/download/install.sh | sh
```

It downloads the latest release for the machine, checks its SHA256 and puts gitsi in `%LOCALAPPDATA%\gitsi\bin`, which it adds to
the account's PATH, or in `~/.local/bin`. Run it again to update. `GITSI_VERSION` in the environment chooses another version.

### Linux and macOS preview

On a Unix hub, run `gitsi setup hub -dry-run` to preview the paths,
then `gitsi setup hub` as the account that will accept SSH connections. This creates the hub folders and publishes
`~/.gitsi/gitsi`. Configure SSH, authorized keys and the firewall separately. Windows SSH setup flags are rejected.
If using a custom `-home`, put the published executable on the non-interactive SSH session's PATH.

On an edge paired with a Unix hub, `run` uses the remote shell and `job start` uses `/bin/sh`. Git must be on the
hub's PATH for `-repo`. The Linux clipboard adapter uses wl-clipboard on Wayland or xclip on X11 for text, PNG and local
file lists. macOS uses pbcopy and pbpaste for text, plus the built-in osascript interface for PNG and Finder file lists.
The tray and shared clipboard watcher still require Windows.
See the [roadmap](docs/ROADMAP.md) for remaining compatibility work.

A folder sent with `send` keeps its files' contents and, on Linux and macOS, their executable bits. A single file arrives
without them. Ownership, timestamps and other permission bits are not kept, and links are rejected.

### Windows, by hand

Download `gitsi-<version>-windows-amd64.zip` (or `arm64`) from the [releases](https://github.com/ShizukaJiku/gitsi/releases),
check it against `SHA256SUMS.txt`, and put `gitsi.exe` in a folder on your PATH:

```powershell
Get-FileHash .\gitsi-<version>-windows-amd64.zip -Algorithm SHA256     # compare with SHA256SUMS.txt
Expand-Archive .\gitsi-<version>-windows-amd64.zip $env:LOCALAPPDATA\gitsi\bin
[Environment]::SetEnvironmentVariable("Path", [Environment]::GetEnvironmentVariable("Path", "User") + ";$env:LOCALAPPDATA\gitsi\bin", "User")
gitsi version
```

Run the same gitsi version on every machine: it is what is tested. To upgrade, run `gitsi update` on the hub (it installs the latest
release and publishes it) and then `gitsi update` on each edge. Meanwhile a hub and an edge of the same or the previous major version
work together with the commands both have, and one that the other lacks says so (`docs/DECISIONS.md`, D60). Changing the hub's machine
needs 5.0 on all of them.

Once paired, the edge gets the exact same binary from the hub with `gitsi update`. To build from source, see [Development](#development).

## Quick start
One command on each machine. The hub decides its own folder layout (repos, mailbox, jobs, binary) and announces it: the edge never
configures hub paths.

```powershell
# 1. EDGE: creates the key ~/.ssh/gitsi_ed25519 and the ~/.ssh/config block, prints the exact command for the hub and waits.
gitsi setup edge -host <hub-ip> -user <user-on-the-hub>

# 2. HUB (as administrator): the line step 1 printed. It installs and hardens OpenSSH (key only, local forwarding only),
#    registers the edge's key and admits its address in the firewall. On a machine without the -host address it changes nothing.
gitsi setup hub -host <hub-ip> -edge <user@machine> -edge-ip <edge-ip> -public-key "ssh-ed25519 ..." -user <user-on-the-hub> [-dry-run]

# 3. EDGE: step 1 finishes on its own. Compare the hub's fingerprint it shows with the one step 2 printed.
gitsi check                                   # end-to-end report
```

A hub admits several edges: repeat both steps for each; the ones already admitted stay. `gitsi setup hub ls` lists them, with their
addresses and keys, and `gitsi setup hub rm <name>` removes one. `setup hub` and `gitsi check` warn when another firewall rule opens
the same port.

An edge that may become the hub later is prepared once, as Administrator. It stays an edge, with its SSH server on for the hub and the
other edges, which can already log in to it:

```powershell
gitsi setup hub -reserve [-tunnel <host>] [-dry-run]   # -tunnel: a tunnel to THIS machine, for the edges on other networks
```

The hub says which machines to admit, logs in to check it and introduces this machine to the other edges, which say so when they
learn it (`gitsi watch`, or `gitsi machines`). Run it again after admitting or removing an edge on the hub: an edge
removed there still enters the reserve until then. `gitsi check` on it looks at its SSH server, its firewall rule and its address.
`gitsi setup hub -reserve -off` ends it: the SSH server closes, the keys of the other machines go, yours stay, and the hub stops
copying there. What it had copied stays on the disk, private values included, and the command says where.

When the hub changes machine the edges follow it by themselves: `gitsi watch` at once, and any other command says `The hub is <name>
now` the first time it needs it. The clones go to the new one without touching their remotes.

To change which machine is the hub, on a prepared one:

```powershell
gitsi move here [-dry-run]   # this machine becomes the hub, and the hub one of its edges
```

It copies the repos, the projects with their private values, the mailbox and the aliases while the hub works, closes the hub for the
last copy and hands over. If something fails before that, the hub stays as it was. To go back, run it on the other machine.

A devstack that is running goes along: its Docker images are copied, its containers stop on the old hub and start on the new one,
with empty volumes. If it uses destinations of an edge, the command says what to run on that edge to start it.

While any edge runs `gitsi watch`, the hub also brings the copy on each prepared machine up to date every 15 minutes, private values
included, so that there is little left to copy. `gitsi status` says how old it is, on the hub and on that machine. The waiting mailbox
items are only copied when the hub moves.

When the hub is lost and does not answer, a prepared machine takes its place with that copy:

```powershell
gitsi move here -force [-dry-run]
```

It says how old the copy is and asks; what was done on the hub since then is not in it. The other edges follow it. When the machine
that was the hub is back, it becomes an edge by itself the first time either one sees the other (at a heartbeat of `gitsi watch`):
the repos and projects it holds different, and its waiting mailbox items, are set aside in `~/.gitsi/repos.before-<date>`,
`devstack.before-<date>` and `mailbox.before-<date>`, and `gitsi status` there names them until you delete them. Until that moment an
edge that reaches it still uses it.

To copy the hub to a machine that is not prepared as a reserve, set it up with `setup hub` and run `gitsi setup move` on the current one:

```powershell
gitsi setup move -host <new-hub-ip> -user <user-on-it> -dry-run   # what would be copied, and what the new hub lacks to build
gitsi setup move -host <new-hub-ip> -user <user-on-it>            # copies it and checks the copy; run it again to copy what changed
```

It copies the bridge repos with every branch and mirror, the registered devstack projects with their private values, the folders of
this machine those values name, the proxy's CAs and the agents' hosts. The current hub keeps working. On the new one no branch is
overwritten, and a file that was different goes to `~/.gitsi/before-move`.

With `-hostkey SHA256:...`, `setup edge` compares the fingerprint itself, pins it, and a different one aborts before the configuration
is saved. `gitsi` with no arguments says whether the machine is an **EDGE** or a **HUB** and shows only what applies to
it. The role is saved in `~/.gitsi/config.json` during setup; it is never detected.

## Tab completion
```powershell
gitsi setup completion      # once per machine: Tab completes commands, options, services, repos and config keys
```
It goes into the PowerShell profile (Windows PowerShell and PowerShell 7) and takes effect in a new console; `gitsi setup
completion -off` removes it. In Windows PowerShell 5.1 options appear with Tab after a space (`gitsi take <Tab>`); PowerShell 7
also completes `gitsi take -l<Tab>`. If the execution policy does not allow loading the profile, gitsi says so; then, per console:
`gitsi setup completion -print | Out-String | Invoke-Expression`.

## Uninstall

```powershell
gitsi uninstall -dry-run    # what it would remove from this machine
gitsi uninstall             # removes it after asking (-yes skips the question); on a hub, as Administrator
```

It closes gitsi, removes its settings and state, its SSH block and default key, the tab completion, the PATH entries, the logon
entry and the docker context. On a hub, and on an edge prepared to replace it, it also restores `sshd_config`, leaves `sshd` stopped,
removes the firewall rule and the keys gitsi generated from `authorized_keys`. It keeps repos (also the copies of the hub's), git remotes, received files, other keys, custom key files, Docker
resources and OpenSSH itself. It acts only on
the machine where it runs, and ends by naming the program file to delete. What `gitsi send` left waiting for the hub is deleted too:
the list says so, and `gitsi send -queued` sends it first.

## Commands at a glance
| Group | Purpose | Commands |
|---|---|---|
| `setup` | prepare the machine and set its role | `edge`, `hub` (`hub ls`, `hub rm`: its edges), `key` (change the edge's key without cutting access), `move` (copy what the hub holds to another one), `tunnel-token` (the token of the hub's tunnel), `completion` (Tab in PowerShell) |
| `move` | change which machine is the hub | `here` (this one becomes the hub, and the hub one of its edges; `-force` when the hub is lost) |
| `repo` | Git repos through the bridge | `share` `get` `list` `sync` `status` `publish` |
| `mirror` | origin branches the edge keeps mirrored on the bridge | `add` `ls` `rm` `sync` |
| `provider` | commands the edge serves to a devstack target (`provider: <name>`), opt-in with the `gateway` policy | `add` `ls` `rm` |
| `svc` | hub services through `-L` tunnels | `add` `rm` `ls` `up` |
| `gateway` | CLI-managed TCP routing | `up` `down` `status` `listener` `profile` `switch` `edge` `target` `check` `config` `revision` `connection` `logs` |
| `job` | long jobs on the hub | `start` `ls` `logs` `stop` `get` |
| `agent` | an agent that uses the other machine: commands on an edge that keeps a session open, or a way out through the hub | `open` `chat` `install` (edge) `run` `ls` `host` (hub) |
| `devstack` | a versioned Compose selection on the hub | `doctor` `inspect` `plan` `up` `status` `routes` `connect` (edge) `stop` `test` `debug` `deploy` `undo` `follow` `watch` `register` `projects` `checkout` `config` `proxy` (edge) `proxies` (hub) (see [the guide](#guide-compose-devstack-devstack)) |
| (top level) | | `send` `take` (mailbox, on both machines), `status`, `check` (`--active`), `config`, `connect`, `run`, `update`, `policy`, `watch`, `machines`, `clean`, `docker`, `uninstall`, `version` |

Daily shortcuts: `status`, `share`, `sync`, `publish`, `send`, `take`. `gitsi <group>` lists the group's commands and
`gitsi <command> -h` shows its options. `gitsi --json <command>` prints JSON, or fails with code 2 when the command has no JSON form.

## Guide: repos through the bridge
```powershell
gitsi share                 # EDGE: copies the current repo to the hub (right branch and owner) and adds the 'hub' remote
gitsi repo get <name>       # HUB: working clone of the local bridge, in the current folder
gitsi sync                  # both: pulls and pushes the current branch (never a silent merge)
gitsi publish               # EDGE: pushes the branch to origin as one commit of yours (never to the bridge) and prints the PR URL
gitsi repo get <name>       # EDGE: brings a repo born on the hub (without origin: git remote add origin <url>)
gitsi repo list             # the bridge's repos
gitsi repo status [-fetch]  # what is left to send/receive against the bridge and origin
```
When the edge rewrote commits it already had (amend, rebase), `sync` replaces them on the bridge; `gitsi sync` on the hub then takes
the edge's version. If both sides have new commits, `sync` on the edge shows the hub's and asks whether to replace them. A replaced
version stays in a hidden ref of the bridge (the last one of each branch). On the hub, `sync` never discards commits that were not
on the bridge, nor uncommitted changes. The edge only sees what the hub has synced: sync there before switching machines.

`publish` squashes the branch and sets your Git user as the author, without touching your local branch or the bridge, and replaces
the branch on origin with `--force-with-lease`, showing the commits and their authors. It stops when origin has someone's commits
that would be lost, asks before replacing commits it did not publish, and never rewrites shared branches (the default one,
`develop`, `release/*`...). The PR goes to the shared branch yours comes from; `-base <branch>` chooses another.

The full cycle (edge -> hub -> origin) is in [`docs/WORKFLOW.md`](docs/WORKFLOW.md).

## Guide: following origin branches (`mirror`)
The hub does not reach the origin, so the edge keeps the branches the hub must follow (the team's `development`, `main`...)
mirrored on the bridge. Only the edge decides what is followed, and nothing is merged or touched: the mirror lives in hidden refs
of the bridge repo (`refs/gitsi/mirror/<branch>`), apart from the branches shared with `sync`
([`docs/MIRROR.md`](docs/MIRROR.md)).
```powershell
gitsi mirror add app https://github.com/acme/app.git -branch development   # EDGE: follow a branch (repeat -branch for more)
gitsi mirror add -list repos.txt     # EDGE: several, one "<name> <origin-url> <branch>..." per line; shows them and asks
gitsi mirror sync [<name>...]        # EDGE: bring what changed now, of all or of those repos (only the branches whose tip moved travel)
gitsi mirror ls                      # EDGE: what it follows, the last check and the last error of each
gitsi mirror rm app [-branch dev]    # EDGE: stop following it (the bridge repo stays)
gitsi mirror ls                      # HUB: what each edge mirrors, its last cycle and errors; STALE when it stopped checking
git fetch; git log HEAD..mirror/development   # HUB, in a working clone (repo get): the mirrors show as mirror/<branch>
```
The first `add` seeds the edge's copy from the bridge, so only what the bridge lacks comes from the origin. Toward the origin git
never asks anything: an expired credential is an error of that repo, and the others go on. Origin URLs are `https://`, `ssh://` or
`user@host:path`.

## Guide: mailbox for files, folders, text and images (opt-in)
The hub never pushes to the edge: everything goes through a mailbox on the hub and the edge starts it. Transfers resume and are
verified with SHA256. `send` and `take` are the same verbs on both machines; each knows which mailbox to use:

| | `gitsi send` | `gitsi take` |
|---|---|---|
| edge | to the hub's inbox | from the hub's outbox |
| hub | to the outbox (for the edge) | from the inbox (what the edge sent) |

Bare, on both: `send` sends what you copied (files or folders from Explorer, an image or a text) and `take` brings the latest item
to the clipboard, ready to paste. On the edge, the first time gitsi explains what it enables and asks whether to turn it on (y/N);
it is recorded in audit.log. The hub does not need it.
```powershell
gitsi send                                 # what you copied (Ctrl+C in Explorer, a screenshot, a text)
gitsi take                                 # the latest, to the clipboard: text as text; a file or folder to paste with Ctrl+V
gitsi send report.pdf folder\              # paths: files and folders (compressed tar); repeating the command resumes
gitsi send proj\ -exclude node_modules -exclude *.log   # skips entries by name when packing folders (it does not read content)
                                                       # or always: a .gitsiignore in the folder, one pattern per line
gitsi send -text "message"                 # or: type notes.txt | gitsi send -text - -name notes.txt
gitsi take -last                           # the latest, to Downloads\gitsi
gitsi take -list                           # [1] report.pdf  [2] meeting notes ...
gitsi take 2                               # that list number (or its id)
gitsi take -dir D:\in -keep 1 2            # those, to another folder, keeping them in the mailbox; never overwrites
gitsi take -show 1                         # view a text without taking it out of the mailbox
gitsi take -rm 2 3                         # discard without bringing them
```

**Without a hub.** What an edge sends while the hub does not answer is kept on the edge as it was, and goes by itself when the hub is
back, while `gitsi watch` runs, or with the next `send`. `gitsi status` says how much waits.
```powershell
gitsi send -queued                         # send now what waits
gitsi send -queued -list                   # what waits
gitsi send -queued -rm 1                   # discard one without sending it
```

**Shared mailbox (several edges).** With `gitsi config set mailbox.shared on` on the hub, what any machine sends reaches every
other one: edge A's `send` is taken by edge B and by the hub, never by A again. Each machine takes an item for itself, and it goes
once every machine it was for took it (or after 14 days). `take -list` says who sent each item.
```powershell
gitsi send report.pdf                      # for every other machine: the hub and the other edges
gitsi send -to hub log.txt                 # only the hub (what an agent or watch.report sends to the hub uses it)
gitsi send -to laptop notes.txt            # only that machine: its alias or user@machine (gitsi machines lists them)
```

## Guide: hub services through local tunnels (opt-in)
The edge sees the service on `127.0.0.1`; it never exposes anything.
```powershell
gitsi policy set services on
gitsi svc add postgres                     # predefined port 5432 (also redis, mysql, mongo, ...); others: gitsi svc add api 3000 -local 13000
gitsi svc ls                               # catalog, local tunnel and whether the service answers on the hub
gitsi svc up                               # opens the tunnels in the foreground; Ctrl+C closes them
gitsi svc up postgres                      # a well-known one (postgres, redis, mysql...) is added when missing
gitsi svc up -docker                       # one tunnel per port the hub's containers publish (no catalog)
gitsi svc rm api                           # removes a service from the catalog
```

## Guide: remote execution (opt-in)
```powershell
gitsi policy set exec on
gitsi connect                                              # the hub's shell in this terminal; 'exit' comes back
gitsi connect pc                                           # the same on another machine, by its alias (below)
gitsi run -cwd <path-on-the-hub> docker compose up -d      # live output; returns the remote command's exit code
Get-Content s.ps1 | gitsi run 'gitsi agent run -shell powershell -'   # what is piped in is the remote command's input
gitsi run -repo npm test                                   # from a shared repo: the folder as it is (uncommitted changes too)
                                                           # goes to the hub's working clone and the command runs there
gitsi run -repo -get TestResults dotnet test               # when it ends (even on failure) brings that path to Downloads\gitsi
gitsi job start -cwd <path-on-the-hub> dotnet test         # long job: it keeps going when the session closes
gitsi job start -repo dotnet test                          # the same over the folder as it is (like run -repo)
gitsi job ls ; gitsi job logs 1 -f ; gitsi job stop 1      # by list number (or by id)
gitsi job get 1 TestResults                                # finished: brings that path of its folder to Downloads\gitsi
```
Quotes inside a script: Windows PowerShell 5.1 drops the double quotes of an argument when it calls a program (`docker exec api sh -c 'curl
"http://..."'` arrives without them, and the program fails with an error of its own). Run the script with `pwsh` (7.3 or later) where it is
installed, write them as `\"`, or pipe the inner script instead: `Get-Content s.sh -Raw | docker exec -i api sh -s`.

`gitsi connect <machine>` opens the shell of any machine that accepts connections: the hub, and the ones prepared with
`gitsi setup hub -reserve`, whichever is the hub now. It goes straight there, even when the hub is off, by its address or its tunnel, and
only if it presents the host key the hub introduced it with. It works from the hub too. A machine that is only an edge accepts none.

## Guide: an agent on the hub that uses the edge (opt-in)
A coding agent on the hub often needs something only the edge has. Open a session on the edge and, while that terminal stays open,
the hub runs commands there ([`docs/AGENT.md`](docs/AGENT.md), with what to know before opening one):
```powershell
gitsi policy set agentexec on                 # EDGE, once
gitsi agent open                              # EDGE: shows every command; -ask asks before each one; Ctrl+C closes it
gitsi agent ls                                # HUB: which edges have a session open
gitsi agent run -- gh pr list --json title    # HUB: live output and the command's exit code
gitsi agent run -shell powershell "Get-ChildItem | Select-Object -First 5"
```
Files travel by the mailbox: `gitsi agent run -- gitsi send -to hub <file>` on the hub and then `gitsi take -dir <folder> <id>`.

The other way around, an agent that runs on the edge can go out through the hub, only toward the hosts the hub lists:
```powershell
gitsi agent host add claude                   # HUB: what Claude Code needs (or codex, a host, *.domain)
gitsi policy set egress on                    # EDGE, once
gitsi agent install claude                    # EDGE, if it does not have it: brings the hub's
gitsi agent chat -- claude                    # EDGE: the agent as always; every other host goes out from the edge itself
```

## Guide: the hub's Docker from the edge
The edge uses the hub's Docker with the **official**, unmodified Docker client: Docker talks over SSH on its own
(`host=ssh://gitsi-hub`, the same alias and key as gitsi), without opening Docker ports or touching the firewall.
```powershell
gitsi docker     # EDGE: downloads docker.exe and the compose/buildx plugins from the hub (SHA256), adds their folder to the
                 # account's PATH, creates the gitsi-hub context, makes it current and checks the hub's engine. Re-run to update.
docker ps        # (in a new terminal) everything goes to the hub's Docker: run, build (with your local files), compose...
```
The hub publishes the client with `gitsi update -publish` (when Docker Desktop is installed). Docker Desktop must be running on
the hub. Remember: `-p 5432:5432` publishes the port on the hub (to use it from the edge: `gitsi svc up`) and `-v C:\path:/x`
mounts a hub folder.

## Guide: Compose devstack (`devstack`)

`gitsi devstack inspect` shows the dependencies of a component. `gitsi devstack plan` shows what an `up` would change, and why (`-all`: the whole selection).
`gitsi devstack routes` shows what each consumer of a remote destination resolves, live. `gitsi devstack doctor` reports, read-only and all at once, what would stop `up` and the command that fixes each.
`gitsi devstack up` prepares the selected services, `gitsi devstack status` reports progress, and `gitsi devstack stop`
stops a selection and keeps its volumes. See the [devstack guide](docs/DEVSTACK.md) for the manifest and the local example.

`gitsi devstack register` registers a public manifest snapshot on the hub so the paired edge can use `--project <name>`.
`gitsi devstack checkout` creates an editable clone from a mirrored branch on the hub.
`gitsi devstack projects` lists registered and applied projects. From a service repository, on the hub or on any paired edge,
`gitsi devstack debug` builds your uncommitted source on the hub and attaches a JVM debug port to that service (from an edge it
sends the changes as a patch; the `send` and `exec` features must be on), `gitsi devstack deploy` does the same without the debugger,
for a service of any technology and a branch that is only on your machine, `gitsi devstack undo` restores its previous deployment, and
`gitsi devstack follow` returns it to the mirror. `gitsi devstack test` runs the working copy's Maven tests without deploying
anything (`--test` narrows them). On the VPN edge, `gitsi devstack proxy` keeps a build proxy open for the hub's builds, and
`gitsi devstack proxies` lists the open ones. Use `gitsi devstack watch` to follow mirror changes on the hub.
`gitsi devstack config list` shows required values on the current machine. `gitsi devstack config import` merges a `.env`
or a JSON object (`--file`, or standard input) into the current
machine's private configuration; `gitsi devstack config set KEY` stores one value typed at a hidden prompt.

### Guide: debug a hub service from a second edge

Setup: the hub runs the stack (Docker, every microservice); one edge is your development PC; another edge, the laptop with
the VPN, keeps a proxy open for builds that need the company's network. Each edge is paired with the hub as usual
(`gitsi setup edge`), all three run the same gitsi, and `exec` and `send` are on in the development PC's policy.

1. On the VPN edge, keep the proxy open in its own terminal: `gitsi devstack proxy` (policy `gateway`; Ctrl+C closes it). On the
   hub, `gitsi devstack proxies` lists it.
2. Bring the stack up once from any edge: `gitsi devstack up` (later, `-update` brings new commits).
3. On the development PC, in the service's repository: `gitsi devstack debug` (add `--project` and `--service` when several
   services use that repository, `--via <edge>` when several edges keep a proxy open).
4. It prints the local port of the debugger and, with an `.idea` folder, writes the IntelliJ Remote JVM Debug configuration.
   Attach the IDE to `127.0.0.1:<port>`. Ctrl+C closes only the tunnel; `gitsi devstack undo` restores the previous deployment
   and `gitsi devstack follow` returns the service to the mirror.

To only try a change, `gitsi devstack deploy` takes the place of step 3: no debugger, no port and no tunnel, and the terminal is free
when it ends. The branch is not pushed anywhere.

See [DEVSTACK.md](docs/DEVSTACK.md) for what travels and what the hub keeps.

## Guide: hub notices (`watch`)
The edge keeps a terminal listening and the hub tells it what happens. The edge opens the session and only notices travel, never
commands ([`docs/WATCH.md`](docs/WATCH.md)).
```powershell
gitsi watch      # EDGE: new version, outbox item, finished job, bridge branch that changes; Ctrl+C quits
gitsi machines   # EDGE or HUB: the hub and its edges, with their aliases, version and last heartbeat
gitsi machines rename <user@machine> laptop   # from then on, 'laptop' names it: send -to, agent run -edge, --via
```
Automatic reactions, opt-in (all off by default):
```powershell
gitsi config set watch.auto_update on                           # install the new version on its own (and restart watch)
gitsi config set watch.auto_take C:\Users\me\Downloads\gitsi    # pull whatever reaches the outbox
gitsi config set watch.report on                                # leave each reaction's result in the hub's inbox
gitsi config set watch.auto_fetch on                            # with watch open inside a repo: git fetch when it changes on the hub
gitsi config set watch.mirror on                                # every 10 min: gitsi mirror sync (the origin branches this edge follows)
```
With `gitsi watch -tray` it lives in the tray instead, and its menu covers daily use without typing commands: the mailbox
(take, view, discard, send what you copied), the repos' working folders (state, sync, publish, get one from the hub), the hub's
services (open and close tunnels), jobs (output, stop), the settings and the optional features (turned on after explaining them).
The icon's dot shows the state ([`docs/TRAY.md`](docs/TRAY.md)).

When the network drops or the hub goes off, `watch` reconnects on its own (5 s, 10 s, 30 s, 1 min, up to 5 min) and neither
repeats nor loses notices.

## Guide: shared clipboard
Copy on one machine and paste on the other: Ctrl+C, then **Ctrl+Shift+Alt+C** sends what you copied, and Ctrl+V on the other
machine. It works both ways while `watch` runs on both, inside the session the edge already opens ([`docs/CLIP.md`](docs/CLIP.md)).
```powershell
gitsi policy set clip on              # on each machine
gitsi watch -tray                     # on each machine: watch in the tray (or gitsi watch, in a terminal)
gitsi watch -autostart on             # HUB only: start it when you log on (the edge always starts it by hand)
gitsi config set clip.auto on         # send every copy, not only on the hotkey (also from the tray menu)
gitsi config set clip.hotkey ctrl+shift+alt+v
gitsi config set clip.max_size_mb 50  # largest item sent or accepted (in MiB, 20 by default)
```
Text, images and files copied in Explorer travel; only the latest copy, for 10 minutes. Auto mode does not send what password
managers mark as private.

## Status, diagnosis and updates
```powershell
gitsi status                # at a glance: the hub and its version, the mailbox, the jobs and this folder's repo
                            # (on the hub: also what waits in the outbox for the edge, and since when)
gitsi check                 # everything that changes nothing: tools, network, login, hub, -L tunnel, protocol and version
gitsi check --active        # also tests sending and running, only when those features are enabled
gitsi update                # HUB: installs the latest GitHub release, verifies its SHA256 and publishes it for the edges
gitsi update -publish       # HUB: publishes its binary (add other systems' gitsi as files: update -publish <file>...)
gitsi update                # EDGE: downloads the one for its system and verifies its SHA256 (gitsi update -check only compares)
gitsi policy                # which optional features are enabled; gitsi policy set <feature> on|off
```

## What is deleted on its own (`clean`)
So that nothing piles up, gitsi applies a fixed retention when used (no background processes: when a session opens on the hub, when
the mailbox is used or when something is received; at most once an hour on the hub).

| What | Where | Deleted |
|---|---|---|
| Mailbox items (inbox and outbox) | hub | after 14 days |
| Finished or lost jobs (folder and log) | hub | after 14 days; running ones never |
| `run -repo` working clones | hub | after 30 days unused |
| Partial `take` downloads | the receiving machine (edge or hub) | after 7 days (recent ones resume) |
| `take -clip` copies and files received on the shared clipboard | the receiving machine (edge or hub) | after 7 days |
| The shared clipboard's slot | hub | after 10 minutes |
| The mailbox a change of hub set aside (`mailbox.before-<date>`) | the machine that was the hub | after 7 days; never one with items that may be only there (`gitsi status` names it) |
| An edge's mirror report (`mirror ls`) | hub | after 14 days without a cycle |
| The local copy of a mirror no longer followed | edge | with `gitsi clean`, once a day old (`mirror rm` already removes it) |
| `watch.log` (watch in the tray) | both | past 1 MiB it becomes `watch.log.1` |
| `audit.log` | both | past 1 MiB it becomes `audit.log.1` |

```powershell
gitsi clean -dry-run      # what would be deleted now (on the hub or the edge, depending on the role)
gitsi clean               # delete it now
```

## Where everything lives on the hub
Nobody has to choose paths: the hub uses defaults under its home folder and **announces them** in the protocol greeting.
```
<hub profile>\.gitsi\              <- Home (changed on the hub: gitsi config set home <path>)
    gitsi.exe                       the binary edges download (gitsi update)
    repos\                          the repo bridge (<name>.git); created by the first share
    mailbox\                        the mailbox (inbox / outbox)
    jobs\                           background jobs
    clip\                           the shared clipboard's slot (the latest copy, for 10 minutes)
    work\<repo>\                    each repo's working clone for run -repo (keeps ignored files)
    machines\                       the machines the hub knows, their aliases and the state of the copies on the reserves
```
A hub that already keeps its repos elsewhere sets `gitsi config set repos_dir <path>` on the hub. The edge **discovers** the layout
with a greeting and caches it for 10 minutes (`gitsi check` shows and refreshes it); it neither stores nor accepts hub paths.

## Configuration
```powershell
gitsi config                       # shows the configuration (JSON)
gitsi config get hub.user          # one value
gitsi config set hub.host 10.0.0.9 # validates the value and, when it affects the connection, also updates the ~/.ssh/config block git uses
gitsi config path                  # where the file is
```
Edge keys: `hub.host`, `hub.addresses`, `hub.tunnel_host`, `hub.tunnel_command`, `hub.user`, `hub.port`, `hub.key_file`, `hub.alias`, `remote_name`, `watch.*`. Both machines: `watch.menu_hotkey`, `clip.hotkey`, `clip.auto`,
`clip.max_size_mb`. **Hub-only** keys: `home`, `repos_dir`, `mailbox.shared` (rejected on an edge: the hub decides them). The role is not changed here: use `gitsi setup`. `hub.os` is not set
by hand: `setup edge` learns it from the hub's greeting.

A hub that changes network has an address on each one: list them in `hub.addresses`, or run `setup edge` once on each network. When the
one in use stops answering, gitsi changes to the first of the others that presents the same host key, and updates `hub.host` and the
block git uses:

```powershell
gitsi config set hub.addresses 10.0.0.9,192.168.137.1
```
Plain `git` does not look for the hub: after changing network, run any gitsi command that talks to it, or keep `gitsi watch` running.

Away from the hub's network, a tunnel you host can carry the connection (the hub opens no port to the internet). Give the tunnel's
host and the command OpenSSH runs to reach it (`%h` is that host); it is used only while no address answers:

```powershell
gitsi config set hub.tunnel_host ssh.example.com
gitsi config set hub.tunnel_command "cloudflared access ssh --hostname %h"
```
gitsi carries a WebSocket tunnel such as Cloudflare's itself, so the edge needs no tunnel client: save the tunnel's service
token once (the client id and the secret on stdin, one per line) and name `gitsi tunnel-proxy`. How to host the tunnel and what
to do when it fails: [`docs/TUNNEL.md`](docs/TUNNEL.md).

```powershell
gitsi setup tunnel-token
gitsi config set hub.tunnel_command "gitsi tunnel-proxy %h"
```
Through the tunnel the hub must present the key already known for its address: pair on its network first (`setup edge`), or,
away from it, give `setup edge` the tunnel and the fingerprint `gitsi setup hub` showed. The key read through the tunnel must
match it:

```powershell
gitsi setup edge -host 10.0.0.9 -user ana -tunnel ssh.example.com -tunnel-command "cloudflared access ssh --hostname %h" -hostkey SHA256:...
```
`gitsi status` and `gitsi check` say when the connection went through the tunnel. On the hub's network, `check` and
`setup edge` try the tunnel as well, so a wrong command or an expired access shows up before you leave. Once used, the tunnel is kept for 10 minutes before the addresses are asked
again, and the block git uses follows it. With `gitsi watch` running, it asks every 5 minutes instead, so no command waits for
the LAN, and its sessions move back off the tunnel once the hub's network answers.

## Global options and output
They go **before** the command (after it they belong to the command, so they never clash with its flags):
```powershell
gitsi -v repo list        # verbose: each real ssh command, how long it takes and where (connection, login, output)
gitsi -q send report.pdf  # quiet: no progress or side information; results and errors stay
gitsi --json check        # pure JSON on stdout (also: svc ls, job ls, take -list, repo list, edges)
gitsi -v config show      # also each setting's effective value and where it comes from, and the GITSI_ variables set
gitsi -v check            # also the options OpenSSH really applies to the hub (ssh -G)
```
Also `GITSI_VERBOSE=1` and `GITSI_QUIET=1`. `-v` and `-q` do not combine. `gitsi version` shows each binary's version, commit and
build date.

## Errors and exit codes
Network, key and fingerprint failures are **explained**: they give the cause, what to do, and exit with a stable code per category.
```
$ gitsi repo list
repo list: could not connect to the hub (192.0.2.10) [ssh: connect to host ... Connection timed out]
  -> check that the hub is on, reachable from this network (a VPN may hide the local network) and that its firewall admits this machine. Details: gitsi check
```
| Code | Meaning |
|---|---|
| 0 | success |
| 1 | uncategorized error |
| 2 | wrong usage (unknown command or flag, wrong role) |
| 10 | configuration missing or invalid (hub not set up, missing key, name that does not resolve) |
| 11 | network: the hub does not answer (off, another network, firewall) |
| 12 | authentication: the hub rejected the key |
| 13 | hub fingerprint: it does not match the known one |
| 14 | gitsi is not published on the hub (`gitsi update -publish` on the hub) |
| 15 | optional feature disabled (`gitsi policy set <feature> on`) |
| 16 | integrity: the content does not match its hash |
| 17 | timeout |

`run` also returns the remote command's exit code. Connections fail within 10 s (they do not hang on a hub that is off).

## Development
Go (version in `go.mod`), standard library only.
```powershell
.\scripts\build.ps1 [-Publish] [-Dist] [-Fast] [-SkipTests] [-Version X]   # vet + tests + build with version/commit/date
.\scripts\e2e-ssh.ps1 [-RealClipboard]       # tests against a disposable REAL sshd: starts, tests and cleans up on its own
.\scripts\race.ps1 [-Count N] [-Run regex]   # race detector (-race) in a Linux Docker container, read-only code
.\scripts\measure-ssh.ps1                   # on a real edge: where short commands spend their time (read-only commands)
.\scripts\measure-send.ps1 -HubHost u@hub  # on a real edge: send vs scp for a big file and for many small files
```
`build.ps1 -Publish` makes the new binary available to edges (`gitsi update`); `-Dist` builds the release archives and checksums
in `dist\`. `e2e-ssh.ps1` does not touch the system's sshd service, the firewall or `authorized_keys`; with `-RealClipboard` it
also tests `send -clip` (it overwrites your session's clipboard). The CI runs vet, tests and the built binary on Windows, Linux
(with the race detector) and macOS, the build of every target, the CLI contracts over OpenSSH, the end-to-end suite over a real
sshd on Windows, fuzzing, `staticcheck`, CodeQL and `govulncheck`; what it cannot prove is in
[`docs/RELEASE-CHECK.md`](docs/RELEASE-CHECK.md). Contribution rules are in [`CONTRIBUTING.md`](CONTRIBUTING.md) and the
[code of conduct](CODE_OF_CONDUCT.md).

## Documentation
- [`docs/PHILOSOPHY.md`](docs/PHILOSOPHY.md) - the project's principles
- [`docs/ARCHITECTURE.md`](docs/ARCHITECTURE.md) - layers, mailbox, protocol, CLI map
- [`docs/HUB-OPS.md`](docs/HUB-OPS.md) - the `gitsi __hub` contract: how the edge asks the hub for an operation
- [`docs/DECISIONS.md`](docs/DECISIONS.md) - current design decisions, by topic
- [`docs/RELEASE-CHECK.md`](docs/RELEASE-CHECK.md) - what the CI proves and what to check by hand before a release
- [`docs/WORKFLOW.md`](docs/WORKFLOW.md) - the edge <-> hub <-> origin workflow
- [`docs/AGENT.md`](docs/AGENT.md) - agents that use the other machine: commands on an edge that opens a session, a way out through the hub, and what to know first
- [`docs/WATCH.md`](docs/WATCH.md) - design of `gitsi watch` (hub notices and reactions)
- [`docs/TUNNEL.md`](docs/TUNNEL.md) - reaching the hub through a tunnel from another network: hosting it, the edge's token, failures
- [`docs/MIRROR.md`](docs/MIRROR.md) - design of `gitsi mirror` (origin branches the edge keeps on the bridge)
- [`docs/DEVSTACK.md`](docs/DEVSTACK.md) - manifest, selection and Compose workspace for `gitsi devstack`
- [`docs/CLIP.md`](docs/CLIP.md) - the shared clipboard between hub and edge (design and behavior)
- [`docs/SECURITY-REVIEW.md`](docs/SECURITY-REVIEW.md) - what gitsi does on a managed machine, for security reviewers
- [`docs/ROADMAP.md`](docs/ROADMAP.md) - planned improvements
- [`docs/TESTING.md`](docs/TESTING.md) - gitsi-lab, local OpenSSH, coverage gates and the Tailscale test matrix
- [`CHANGELOG.md`](CHANGELOG.md) - release notes

## License
[GNU Affero General Public License v3.0](LICENSE) © 2026 Shizuka. You may use, study, change and share gitsi; if you distribute a
modified version, or let others use it over a network, you must offer its complete source under the same license. Versions up to
3.9.0 were released under the MIT license and remain so. Contributions follow the [CLA](CLA.md); the name "gitsi" follows the
[trademark policy](TRADEMARK.md).
