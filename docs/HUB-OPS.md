# Hub operations: the `gitsi __hub` contract

The edge runs one hidden command, `gitsi __hub`, and
names the operation it wants. The hub's own gitsi validates the request and runs the operation in Go. PowerShell is left only
for what is the user's own (`run`, `job start`).

This file is the contract between an edge and a hub. Both sides of a 2.0 pair must keep to it; a change that breaks it needs a
new version (see Versions).

## One call

The edge runs, through the ssh it already uses:

```
& '<hub binary>' __hub
```

`<hub binary>` is the path the hub announced in its greeting (`hubview`), validated with `safe.Path`. The edge never builds a
path on the hub.

### Request: stdin
One JSON object, then end of input. At most 1 MiB. Only ASCII: other characters go escaped (`ñ`), because the hub's shell
may re-encode text.

```json
{"v": 1, "op": "repo.list", "args": {}}
```

| Field | Meaning |
|---|---|
| `v` | Contract version: 1. |
| `op` | Operation, `<area>.<verb>`. |
| `args` | The operation's arguments; each operation documents and validates its own. Absent is `{}`. |

### Response: stdout
Exactly one JSON object, ASCII only.

```json
{"v": 1, "ok": true, "result": ["app", "lib"]}
{"v": 1, "ok": false, "error": {"code": "invalid-args", "message": "...", "hint": "...", "exit": 0}}
```

| `error.code` | When |
|---|---|
| `version` | The hub does not speak this `v`. |
| `unknown-op` | The hub has no such operation (an older hub). |
| `invalid-args` | The arguments do not parse or do not pass validation. |
| `forbidden` | The operation is not allowed here: the policy disables it, or this machine is not a hub. |
| `failed` | The operation ran and failed. |

`exit` is set when the failure has a category (`docs/ARCHITECTURE.md`, exit codes 10 to 17): the edge rebuilds it, so its exit
code and advice match the case where the edge itself failed.

### Exit code
0 whenever a response was written, even `ok: false`. Any other outcome means the hub did not answer the contract: an old hub
without `__hub`, a gitsi that could not start, a crash. The edge then reports stderr's last lines.

### Events: stderr
While it runs, an operation may report progress, one line per event:

```
gitsi-event 1 {"type": "progress", "message": "Starting app"}
```

`1` is the event format's version. A line that does not start with `gitsi-event ` is a diagnostic: the edge shows it with
`-v`, and in the error when the hub gave no response.

## Trust boundary
`__hub` runs on the hub with the hub user's rights, with input from an edge. Its rules:
- It only runs on a machine whose role is hub; elsewhere it answers `forbidden`.
- The policy is the edge's opt-in, as for every command: each operation declares the feature it needs (`module.HubOp.Feature`)
  and `Env.CallHub` checks it against the edge's policy before ssh runs, whatever the calling command declares. An operation no
  module declares never leaves the edge. The hub does not check a policy of its own: it cannot verify the edge's, and the
  edge's user already logs in to the hub as the same user.
- Each operation validates its arguments (`safe.*` for names and paths) before touching anything. A path always comes from the
  hub's own layout, never from the request.
- The request is read with a size limit and parsed into a fixed type. Unknown fields are ignored, never executed.

## Through the session of `watch`

A `Quick` operation (a short read: a list or a status) may travel inside an operations session instead of a new ssh (decision
D35). The hub announces `ops/1` in its greeting; the edge's `watch` opens `gitsi serve --stdio` for it and sends `KindOp`
frames `{s, body}` (the same request JSON `__hub` reads from stdin); the hub answers `KindOpOut` frames `{s, err}` (the event
lines of stderr) and a last one `{s, out, done}` (the response line of stdout), and `KindOpCancel {s}` stops one. `{s, done, busy}`
means nothing ran; with `retire` the hub changed, and the edge ends the session once its operations are answered. The envelope,
versions, errors and events are exactly the ones above; only the carrier changes. An older hub simply does not announce
`ops/1`, and the edge goes through ssh. Whole `serve --stdio` sessions (the mailbox, the greeting) travel through `watch` too,
in a session of their own with the capability `session/1` (D35).

## Versions
- `v` changes only when this envelope changes (fields, encoding, how errors travel).
- An operation's `args` and `result` may gain fields: the other side ignores what it does not know.
- Removing or changing the meaning of a field gets a new operation name; the old one stays while edges of the previous
  version exist.
- A 2.0 hub announces in its greeting `hub-ops: 1` (this envelope's version), `os` and `arch` (Go's names: `windows`,
  `amd64`). An edge that does not see `hub-ops` stops before running anything and says the hub runs a gitsi older than 2.0.
  The edge's layout cache keeps `hub_ops`; a cache without it is asked again.
- A 5.0 hub also announces `id` (its identity) and `term` (which change of hub made it the hub; absent when there was none).

## Operations on a reserve
A machine prepared with `gitsi setup hub -reserve` is an edge, and also serves `setup.move-state`, `setup.move-install`,
`setup.move-ready`, `setup.move-images` and `setup.move-activate`, so that the hub can copy to it. In the greeting the hub asks for `reserve/1`: with it
that machine answers as itself, and not with where the hub is.

## When the hub is another machine now
A machine that is not the hub any more serves nothing. To the greeting it answers with an error frame, and to `__hub` with a
`forbidden` error; both carry `message`, for an older edge, and `moved`: the `term` and the `hub` (id, alias, name and how to reach
it). The edge checks that machine and uses it from then on (docs/DECISIONS.md, D53). It does not repeat the operation.

## Operations
| Operation | Args | Result | Feature |
|---|---|---|---|
| `repo.list` | none | names of the bridge's repos (`[]string`) | none |
| `machines.list` | `me` (`id`, `name`, `version`: who asks, which registers it) | the hub and its edges: `id`, `alias`, `name`, `former`, `version`, `role`, `state`, `last_seen`, and `reserve` (how to reach it) when it may become the hub | none |
| `machines.rename` | `me`, `who` (alias, name or id), `alias` | the renamed machine | none |
| `watch.edges` | none | the edges that have listened with `watch`: `edge`, `user`, `version`, `connected`, `since`, `last_ping`, `reactions` | none |
| `jobs.list` | none | the hub's jobs: `id`, `state` (running, exited, lost), `exit`, `started`, `exe`, `cwd` | exec |
| `jobs.logs` | `id`, `offset` (negative: from the end) | `state`, `exit`, `offset` after the read, `data` (at most 1 MiB, base64), `no_job` | exec |
| `jobs.stop` | `id` | `outcome`: stopped, not-running, no-job | exec |
| `jobs.start` | `id` (8 hex, chosen by the edge), `cwd`, `command` (at most 6000 characters), `commit` (a `-repo` job: the clone must still hold it) | `id`, `existing` when a job with that id was already started: a repeated request never starts a second one | exec |
| `repo.ensure-bare` | `name`, `branch` (HEAD of a new repo) | `created`; `branches` of a repo that already existed. A repeated request creates nothing | none |
| `run.prepare` | `name` (the bridge repo), `commit` (the snapshot the edge pushed to `refs/gitsi/run`; without it, the last one pushed) | `work`: the repo's working clone, made equal to that snapshot; refused while a run or a job is using it | exec |
| `run.get` | `repo` (run -repo's working clone) or `job` (the folder that job ran in), `path` relative to it, `commit` (with `repo`: refused when another run replaced it), and `for` (the edge asking: with `mailbox.shared` the item is for it only) | `id` of the outbox item, or `no_path` | take |
| `setup.move-state` | `files` (names of what `setup move` copies), `tools`, `java`, `me` (the machine that asks) | what this hub holds: `repos` (each ref's commit), `projects` (registered revision), `files` (SHA256 of the named ones that exist), `stale` (on a reserve, the private files and certificates of its copy that were not named), `hosts`, `mailbox` (its settings), `hub` and `term` when it is the hub, with `you` (how it reaches the one that asks), and `missing`: the tools and JDKs it lacks | none |
| `setup.reserve-admitted` | - | for `setup hub -reserve`: `hub` (its name and public key), `edges` (name, addresses and public key of each one it admits), `firewall` (every address it admits), `skipped` (keys whose line has options). Public keys only |
| `setup.reserve-login` | `me` (as in `machines.list`), `how` (`host`, `port`, `user`, `host_key`, `tunnel_host`) | the hub pins that fingerprint and logs in to the reserve: it fails unless its firewall, its SSH server and the hub's key all work. Then it keeps `how` and introduces the machine to the edges. Without `how` the machine is a reserve no longer |
| `setup.move-start` | `check` (only look), `id` (the machine that asks to be the hub), `you` (how it reaches this one), `term` (the last change it knows) | `repos`, `projects`, `files` to copy and `missing` tools there. Without `check` it starts the move and answers at once; it refuses while the hub is in use | none |
| `setup.move-yield` | `id` (the machine that took its place) | for a hub that was replaced while it was off. It logs in to that machine, which must be a reserve it knows and the hub with a later term, sets aside what that one lacks and becomes its edge | none |
| `setup.move-progress` | - | `state` (`running`, `failed`, `done`), `step`, `error` of the last move. Once the hub handed over, the answer is the one of a machine that is not the hub | none |
| `setup.move-ready` | `create` (repo -> branch), `drop` (repos), `projects`, `files`, `unref` and `replace` (repo -> ref -> commit), `term`, `done` | only on a reserve: prepares its copy. The repos, projects and files it drops are renamed, not deleted; a ref in `unref` is deleted only at that commit, which goes to the audit; the ones in `replace` only go to the audit, since the push replaces them. It refuses a `term` earlier than the one of the last hub that copied there. `done` (the hub that made it) records that the copy is complete, and with it goes `deployed` (project -> what the hub has deployed), whose commits the next `up` there keeps | none |
| `setup.move-images` | `names`, `builds` (project -> component -> `key`, `image`, `parts`) | only on a reserve: `engine` (whether Docker runs), `memory` (bytes its containers can use) and `images` (the ones of `names` it has: `id`, `sum`). `builds` records there the builds of images that were copied. The images themselves go to the standard input of `gitsi __load-images`. It fails when the `docker` of that machine is another one's | none |
| `setup.move-activate` | `term` | only on a reserve: it becomes the hub with that term, which must be later than the one it knows. Repeating it changes nothing | none |
| `setup.move-install` | `item` (a mailbox upload), `projects` (revision of each one in it), `hosts` | `set_aside`: the folder where files that were different went. The item always leaves the mailbox: it carries private values. Only `devstack/<project>/...`, `proxy-ca/<name>` and `mailbox/<box>/<id>/` `data` and `meta.json` are accepted. With `mailbox` (its settings, which only the copy to a reserve sends) `hosts` is the whole list, and a machine that is the hub refuses, or one that knows a later `term` than the one sent | none |
| `update.binary` | `os`, `arch` (Go's names) | `path` on the hub, `sha256`, `size` of the gitsi published for that platform (an arm64 Windows or macOS edge also gets amd64) | none |
| `agent.binary` | `name` (`claude`), `os`, `arch` | `path` on the hub, `sha256`, `size` of the agent the hub's user has installed; any other program is refused | egress |
| `docker.client-hashes` | none | the published Docker client's pieces by relative path (`docker.exe`, `cli-plugins/docker-compose.exe`, `cli-plugins/docker-buildx.exe`): `found`, `sha256` (lowercase hex), `size`; from the hub's own `<home>/docker-cli` | exec |
| `services.docker-ps` | none | the TCP ports the hub's running containers publish: `name`, `remote_port`, `local_port` (the edge checks each and uses `remote_port` on both sides) | services |
| `services.probe` | `ports` (at most 64) | the ports among them that answer on the hub's loopback (`svc ls`), on any OS | services |
| `devstack.registered` | `project` | the registered revision: `Digest`, `Archive`, and `Source`: `current`, `stale` (a file of the hub folder it was registered from changed, vanished or gained a fragment) or `unknown` (the folder moved); the folder's path never leaves the hub | exec |
| `devstack.config` | `project`, `environment`, `roots` | `keys`: the hub-side variables the selection needs of the registered revision, each `true` (configured) or `false`; never a value | exec |
| `devstack.doctor` | `project`, `environment`, `roots`, `tls_names` (per destination, the server name the edge verified) | `findings` for the registered revision: `side`, `level` (`blocking` or `warning`), `subject`, `message`, `key` and `fix` when the problem is a missing value; never a value | exec |
| `devstack.routes` | `project`, `environment` | `rows` (`destination`, `consumer`, `name`, `resolves`) of the applied selection and the edge `listeners` state per destination | exec |
| `devstack.setvalues` | `project`, `environment`, `values` (a string map; at most 200) | `stored`: how many; it refuses the whole map, writing nothing, when it holds a key only the edge reads. The values travel in the request body, never on a command line, and are not logged | exec |
| `devstack.status` | `project`, `environment`, `observe` | the project's `State` (applied plan, stage, failure, in_progress, destinations) | exec |
| `devstack.plan` | `project`, `environment`, `roots`, `versions` (the commits an up would bring), `item` (16 hex, an uploaded bundle) or `revision` | the `Plan`, with problems in `errors` and what an up would do in `changes` | exec |
| `devstack.check` | as plan | none: an error when a prerequisite is missing | exec |
| `devstack.recover` | `project`, `environment` | the `State` after finishing an interrupted change | exec |
| `devstack.up` | as plan, plus `versions`, `candidates`, `proxy` (the edge's build proxy on the hub's loopback), `keep_on_failure`, `force`, `verbose` | the applied `State`; progress as `progress` events | exec |
| `devstack.stop` | `project`, `environment`, `roots` | the `State` after stopping | exec |
| `devstack.gateway` | `project`, `environment`, `command` (a gateway command) | the gateway's JSON answer | exec |
| `devstack.develop` | `action` (`debug`, `deploy`, `undo`, `follow`), `repos` (names the edge's repository goes by), `edge`, `project`?, `service`?, `base` (a mirrored commit), `patch` (mailbox item, `git diff --binary`, at most 32 MiB), `port`, `via`, `no_proxy`, `branch` and `head` (the edge's own, for the record), `resolve`, `commits` (with `resolve`: the edge's history from the newest, at most 1000) | `candidates` when several services match; else the chosen `project`/`service`, the mirror's `mirror` commit (`resolve`) and `base`, the first of `commits` it has, or the deployed `port`, `commit` and `dirty`; progress as `progress` events | exec |

The devstack operations run the hub's devstack engine with the request validated (project and environment names, bundle
ID, proxy URL); an `up` whose answer is lost is followed by a `devstack.status`, never by a second `up`.

The edge sends in `versions` the commit each repository keeps, from the last `up` of that environment (even a failed one), and
resolves against origin only what has none or what `-update` asks for. A hub that can deploy a commit its mirror's branch moved on
from says so with `keeps_commits` in the answers of `devstack.status` and `devstack.recover`; with another one, the edge
synchronizes every repository, as before 3.9.0.

The hub derives every folder from its own layout or its own job record, never from the request. `repo.ensure-bare` creates
the repo in Go. The hub calls Git directly for `run.prepare` and its published gitsi executable for `run.get`.

Each hub starts a detached Go supervisor for a background job. Windows runs the user's command
in Windows PowerShell and uses a Job Object to stop the process tree. Linux and macOS run the
command through `/bin/sh` and stop its process group. The supervisor captures both output streams,
holds the running lock, and records the exit code. Jobs created by older Windows releases can
still be listed, read, and stopped. Stopping an older job requires a matching PID and creation time.

## Code
- `internal/hubop`: the envelope, `Serve` (hub) and `Call` (edge). It knows no operation.
- `module.HubOp`: an operation, declared by the module that owns it (`HubOps()`); `app` collects them and gives them to `__hub`
  (`internal/modules/hubcmd`), as it does with `serve`'s handlers. A module never imports another.
- `module.Env.CallHub`: what a command uses on the edge.
