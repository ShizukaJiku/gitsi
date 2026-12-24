# Devstack

A project declares its Compose configuration and startup graph in a version 1 YAML manifest. The manifest's root entry is
`x-devstack`. Gitsi uses the installed Compose client to read YAML and to resolve Compose service references. Local mode works
with the local Docker engine and a Gitsi profile without SSH pairing.

~~~powershell
gitsi devstack inspect api --manifest examples/devstack/devstack.yml
gitsi devstack plan --manifest examples/devstack/devstack.yml --env local --service api --json
gitsi devstack up --manifest examples/devstack/devstack.yml --env local --service api
gitsi devstack status --manifest examples/devstack/devstack.yml --env local --json
gitsi devstack stop --manifest examples/devstack/devstack.yml --env local
~~~

The example starts an HTTP API and its Redis database. GET `http://127.0.0.1:18196/` returns Redis's `PONG`. Its
`unrelated` service stays off. Add it explicitly with a second `--service` if needed.

To check a manifest from an edge without touching the project the others use, run `gitsi devstack plan -manifest <path>/devstack.yml`:
the hub reads a temporary copy, and neither the registered revision nor what runs changes. Only `gitsi devstack register`, on the hub,
replaces the registered one. The plan needs every file the manifest names (`files`, `compose`, the environments' `values` and
`overrides`, and the inputs of `build`) next to it; private values and data are not among them.

## Manifest

| Entry | Meaning |
| --- | --- |
| `project`, `version`, `mode` | Workspace identifier, schema version 1, and execution location (`local` or `hub`). |
| `files` | Public project assets referenced by Compose, setup commands, or the manifest. Paths are relative to the manifest. A listed directory includes its regular files. What a service mounts and is not listed here does not reach the hub: `plan`, `up` and `doctor` warn about it. |
| `compose` | Compose groups with ordered `files`, optional interpolation `values` files and an optional stable Compose project `name`. The directory of the first file resolves Compose paths. |
| `components` | Each runtime entry names a Compose `group` and `service`. `kind` can be `infra`, `job`, `service` (default) or `virtual`. Components can add `requires`, document `uses`, declare `labels` and list required Compose interpolation variables. |
| `repositories`, `build` | Repositories name an `origin` and `branch`. The `origin` is a URL that the edge running `plan` or `up` can read without questions (`git ls-remote <origin>`), not an ssh alias of the hub itself. Local mode may use a project-relative Git `path`. A component can name a `repo` and an `image` matching Compose. Use `build.maven` for a Maven JAR packaged with a project Dockerfile (`skip_test_compile: true` builds with `-Dmaven.test.skip=true`, so the tests are not even compiled: faster, but it breaks a module whose test jar another one needs), `build.docker` for Docker builds, or `build.command` for a custom adapter. JVM components can declare `debug: jvm`. |
| `environments` | Overlay files by Compose group, shared interpolation `values`, a workspace-relative private JSON string map, optional nonprivate `variables` and additional `required` variables by component. |
| `components.*.reads` | Files of the component's repository, such as `src/main/resources/application.yml`. `plan`, `up` and `doctor` warn about each `${NAME}` in them, in capitals and without a default, that the container does not receive. |
| `always` | Components every selection includes, in addition to what it names. `stop --service` stops them only when it names them. |
| `parallel`, `components.*.starts_after` | With `parallel: N` (1 to 32) services start without waiting for the services they require, at most N at a time; infrastructure that does not require each other also starts together, and a job waits for what comes before it. A service that cannot start without one of its `requires` names it in `starts_after`. Without `parallel`, each level of `requires` waits for the one below. |
| `failure_patterns` | Regular expressions for the log lines that explain why a service of this project failed, best first (for a JVM: `APPLICATION FAILED TO START`, `Caused by:`). Lines with `ERROR`, `FATAL`, `PANIC`, `panic:` or `Exception` are tried after them. |
| `environments.*.extends`, `local` | An environment starts from another (values, private file, overrides, variables, required keys, targets); what it declares replaces or adds per key. `local` lists targets of the base that are not remote here, so a hybrid profile is `extends: dev` plus `local: [redis-sesion, db-canal]`. Hand-written overrides carry over from the base: put settings that only apply while a dependency is remote in the dependency's `env` instead. |
| `environments.*.targets` | Resolves listed components remotely. Each target specifies a machine-private edge `address_var` containing `host:port`, a gateway listener `port`, private gateway `network`, optional `protocol` (a label; defaults to the check kind, or TCP) and optional `consumers` (without it, the components of the selection that require the destination). A target may set `provider` (`azd-token`, or a command defined on the edge with `gitsi provider add`; see GATEWAY.md) so the edge answers it itself instead of dialing `address_var`, which must then be a loopback address. Set `check.kind` to `http`, `https`, `postgres`, `redis-tls`, `sftp`, `smtp`, `smtps`, `mail` or `tcp` (the connection opening is the check; for protocols that stay silent until a valid client speaks, such as IBM MQ or an Oracle listener). The edge uses machine-private variables named by `tls_name_var`, `path_var` and `transport_var`. A protocol that has no kind is declared as data: `check: {tls: true, send: "PING\r\n", expect: ["+PONG", "-NOAUTH "]}` (TLS first if `tls`, then `send`, and the reply must start with one `expect`; without `expect` the connection opening is the check). `postgres`, `redis-tls`, `sftp`, `smtp`, `smtps` and `tcp` are shortcuts for those fields, and explicit fields win. The check is built in: a manifest cannot supply a command for the edge to run. |
| `dependencies` | A remote dependency declared once for every profile: `requires`, `labels`, `served_by`, the gateway route (`local`, `listen`, `tls_name_var`), the shared `check`, `network`, `env`, `env_for`, `volumes`, `keys`, and one profile entry per environment. It is expanded into a virtual component, a `routing.routes` entry and `environments.<env>.targets`; declaring the same name in those places as well is an error. Detailed below. |
| `trust` | Certificate authorities the consumers of remote destinations accept: see [Certificate authorities](#certificate-authorities). |
| `selections`, `conflicts` | Named lists of roots, and component sets that cannot be active together. Omitting `--service` selects `default` for plan and up. A selection cannot have a component's name: `--service` takes a selection first, so the component could not be chosen alone. |
| `setup`, `routing` | Idempotent setup steps can prepare a Docker bridge with `setup[].network`. `routing.gateway_compose` can start a project gateway on its private network, and `routing.connect_network` attaches the Nginx proxy when a selection includes remote targets. A route may specify a different `remote` component or share a TLS port with other routes via a machine-private `tls_name_var`. |

### The lifecycle of a remote destination

The same steps, in the same order, for every destination (replace names):

~~~text
hub : gitsi devstack register                              # "Unchanged" when nothing differs
edge: gitsi devstack config import --file .env   # or a JSON; a key that belongs to the hub is refused, nothing written
hub : gitsi devstack config set SHOP_DEV_REDIS_PASSWORD    # hidden prompt: no file, no chat
edge: gitsi devstack doctor --project P --env dev --service S
edge: gitsi devstack up     --project P --env dev --service S
edge: gitsi devstack routes --project P --env dev
edge: gitsi devstack stop   --project P --env dev --service S
~~~

| Symptom | Cause | Where to look |
| --- | --- | --- |
| `up` ran the old configuration after an edit | an override or values file was edited before 2.3.0 (the fingerprint ignored its contents) | update Gitsi; the first `up` recreates once |
| `up` starts the local service instead of the destination | the hub runs the registered revision, not your folder | `doctor` warns when the source changed; run `register` on the hub |
| "required variable X is missing" on the hub right after `config import` on the edge | X belongs to the hub (Compose reads it) | `config list` shows each key's side; `config set X` on the hub |
| a connection times out with no other message | the consumer cannot resolve the gateway's `address` | `routes` shows which name resolves and which does not |
| a mounted CA or data file is an empty directory | its bind-mount source did not exist on the hub when Docker started | `doctor` warns about missing sources |
| "Waiting for ..., which is synchronizing the mirrors" or "which has the mirror lock" | a `watch` cycle or another command is synchronizing the mirrors | `up` goes on when it ends (15 minutes at most) |

### Dependencies

`dependencies` declares a remote dependency once for every profile. Anything that is not a
field below is a profile (an environment name) and says where that profile gets the dependency from.

```yaml
x-devstack:
  dependencies:
    db-canal:
      local: postgres:5432        # the route in the local profile points here
      listen: 18542               # stable port on the gateway (omit for a TLS-name route: tls_name_var)
      check: { kind: postgres }
      env:                        # what the components that `requires` it see while it is remote
        POSTGRESQL_URL: "jdbc:postgresql://{gateway}:{listen}/{DB_NAME}?sslmode=require"
      dev: { address: DB_ADDRESS }   # the edge dials the host:port in its value store
      uat: { address: DB_ADDRESS }   # same key name; each profile has its own store
    azure-token:
      listen: 18090
      env: { IDENTITY_ENDPOINT: "http://{gateway}:{listen}/msi/token", IDENTITY_HEADER: gitsi }
      dev: { provider: azd-token, address: TOKEN_ADDRESS }
```

- A profile accepts `address`, `provider`, `port`, `network`, `protocol`, `consumers` and `check`. `port` (the listener on the
  hub's gateway) is derived from the name when omitted (two projects of one hub that run at once and share a dependency's name need a
  `port` in one of them), and `network` from `routing.connect_network`; `protocol` and
  `consumers` are derived as for any target.
- `served_by` names a runtime component that answers the dependency locally: selecting a consumer pulls it in (as a local
  backing), with no effect while the dependency is a remote target.
- `env` goes to every component that requires the dependency; `env_for: {component: {KEY: value}}` adds variables for
  one named component (it need not require the dependency); `volumes` are mounted in every consumer. All of it exists only
  while the profile makes the dependency remote.
- In `env`, `env_for` and `volumes`, `{gateway}` is `routing.proxy`, `{listen}` the route's port and `{tls_name}` its `tls_name_var`. Any other `{KEY}`
  becomes `${KEY:-}` and `{KEY:default}` becomes `${KEY:-default}` (only a key without a default is asked for), so Compose reads it from the environment's values; doctor asks for it because the components that
  require the dependency now require it.
- gitsi generates a Compose override with those variables for the consumers (only when the profile makes the dependency
  remote; the base Compose files are not touched) and adds it last to the group's files. It is part of the deployment
  fingerprint. `gitsi devstack config generated --env dev` prints it.
- `keys: {KEY: "what to put in it"}` documents a value the bindings ask for: `doctor` prints that line next to the missing key
  and `config template --format env` writes it as a comment. The edge address variable gets an automatic line (a real
  host:port reachable over the VPN). The user sets only real DEV values; the manifest builds the `gateway:port`.
- Declaring a dependency's name also as a component, a `routing.routes` entry or an `environments.<env>.targets` is an error.

### Certificate authorities

A destination whose certificate a company's own authority signs is refused by the containers, although the edge, which knows that
authority, reaches it. `doctor` and `up` warn of each one with the authority's name (for checks that speak TLS). To make the
consumers accept it, write the authorities from the edge, inside the project, and declare the file (it adds to a file that already has some):

```
gitsi devstack doctor --project my-shop --env dev -ca-out certs/authorities.pem
```

```yaml
x-devstack:
  trust:
    file: certs/authorities.pem    # PEM, relative to the manifest; it travels with the project
    env:                           # every consumer of a remote destination
      NODE_EXTRA_CA_CERTS: "{ca}"
      SSL_CERT_FILE: "{ca}"
    env_for:                       # one component
      orders-api:
        JAVA_TOOL_OPTIONS: "-Djavax.net.ssl.trustStore={truststore} -Djavax.net.ssl.trustStorePassword=changeit"
```

gitsi mounts the authorities read-only in those consumers, only while a destination is remote: `{ca}` is the PEM file and `{truststore}`
the same authorities as a Java truststore. Which variable a technology reads is the project's to say: `NODE_EXTRA_CA_CERTS` adds to the
authorities it knows, while `SSL_CERT_FILE` (Go, Ruby, OpenSSL, Python), `REQUESTS_CA_BUNDLE` and Java's `trustStore` replace them, so for those the file
must also hold the public ones the service needs. A variable set here replaces the one of the service. Other authorities in the
file recreate the consumers at the next `up`.

### Doctor

`gitsi devstack doctor [--project name | --manifest path] --env <env> --service <selection>` is the read-only form of what `up`
checks before it changes anything. It reports every problem at once, ordered as fixes (blocking before warnings, the hub's
before the edge's), each with the side to run it on and the command when there is one (`gitsi devstack config set KEY ...`,
`gitsi devstack register`). It checks Docker and the build tools, selection ownership, required values on each side, route
names, and that this edge can reach each destination (it only opens connections: it never builds, starts or sends anything). As
warnings it lists a bind-mount source that does not exist on the hub (Docker would create an empty directory owned by root), a
destination without consumers, a service with a variable that points to a bind-mounted certificate file that is not on the hub,
and a hub folder that changed after it was registered. Each missing value is shown with one line of what to put in it when the
manifest documents it (`dependencies.keys`). It exits 1 when something blocks `up`.
On an edge, `up` runs the same value checks and, for a registered project, the hub's checks, and prints this report instead of
stopping at the first error, now including whether each destination is reachable. `--json` prints `findings` and `blocking`.

`doctor --fix` and `up --fix` turn the report into questions: for each value that is missing or invalid they ask for it (the
edge's addresses, TLS names and paths are typed in the open; the hub's values are typed hidden), store it where it belongs
(the hub's through the edge's session, the hub asked first), and check again; `up --fix` goes on when the answers were
enough. `--values-file <file>` (a `.env` or JSON file; implies `--fix`) supplies the values first, taking only the keys that are
missing and ignoring the rest; what it lacks is asked. On a terminal, `up` offers the same without any flag ("Fix the values
now?", then "File with them, or Enter to type them one by one"), so the first `up` of a project can be the only setup step.
An empty answer skips that key. What is not a value (an unreachable destination, a check that fails) is only reported.

`doctor` also warns, host by host, about variables of the selected services that point outside the stack: not a service, container
or alias of the stack, not the gateway or this machine, and not injected by a dependency. It reads the effective Compose model,
so `env_file` contents are included; it shows host names and variable names, never values. `plan` and `up` print the same
warnings. When the applied selection has remote destinations and no edge is answering them, `doctor` and `status` say so.
`status`, `doctor` and `routes` show the same line for each remote destination: `served by <edge> since 10:31`, or
`no edge serves it; <edge> served it until 10:42` once that edge stops offering it (it does after a minute without use, or
when its `up` or `connect` ends). With several edges, the one that reaches the destinations (on the VPN) keeps their addresses:
on another edge, `doctor` and `up` name that edge for each destination it serves or served (`orders-db: served by me@vpn-laptop
since 10:31: its values are on me@vpn-laptop...`) instead of asking for its values, since typing them there would not make them
reachable. Run `up` on that edge. On an
edge it blocks `up` when a destination's check verified a TLS name (`tls_name_var`) that none of the server names injected into
its consumers matches.

### When a service fails

The error carries the line of the log that explains the failure, the names of the variables each remote dependency injected into
that service, and the path on the Compose machine of the whole log (`logs/<component>.log` in the project workspace, one per
component, private values replaced by `***`), written before the rollback replaces the container.

`up --keep-on-failure` does not roll back: what started keeps running and the containers stay available. The next `up` in the
same environment continues that attempt, includes what it requested and creates again what is unhealthy; if it fails without the
flag, everything rolls back to the deployment that preceded the first attempt. `stop` also goes back before stopping.

### Stop

`stop --service X` removes X as a root and stops only what nothing else needs; it then lists what keeps running and why. `stop`
without `--service` stops the whole selection of the environment.

### Routes

After `up`, `gitsi devstack routes [--project name] --env <env>` shows, for the applied selection, whether the edge's listener
of each remote destination is available and what each name a consumer uses to reach the gateway (the routing `address`, the
proxy alias and a route's TLS name) resolves to from inside that consumer's running container (`getent hosts`; "cannot tell"
when the consumer is not running or its image has no `getent`). A consumer that resolves the gateway's alias but not its
`address` is the cause of a connection that times out with no other message. It reads only; it does not open a connection
through the gateway. `--json` prints `rows` and `listeners`.

### Output

Each command answers one question and does not repeat another's. `plan` says how the pieces connect and what each needs;
`doctor` says what is missing or wrong, grouped by machine, one line per key; `up` and `status` say what was applied, grouped
(Services, Infrastructure, Jobs, Destinations, each destination remote or local). While `up` runs it shows its progress as phase
rows (Mirrors, Resolve, Build, Infra, Services), each ending with a state and the time it took, plus one line per service as it
becomes ready and, with `--verbose`, one per process started (`processes.log` in the workspace records them always); an interactive console rewrites the active row with a live timer, a
log writes one line per phase. A remote `up` renders the same rows from the hub's progress. The output is ASCII only (Windows
PowerShell 5.1 mangles UTF-8), long lists are cut at three with `+N`, and file paths stay out of the screen (they are in
`--json`).

### Splitting the manifest

Put extra YAML files with an `x-devstack:` mapping (and nothing else is required) under `devstack.d/`, next to `devstack.yml`, for
example `devstack.d/destinations.yml` or one file per product. Docker Compose merges them after the manifest in path order: maps
merge, lists append, and for a scalar the later file wins. `register` bundles them and the digest changes when one changes; an
edge needs Gitsi 2.2.0 or later to read a registered project that has fragments.

A build command runs on the Compose machine. It receives `GITSI_DEVSTACK_SOURCE`, `GITSI_DEVSTACK_WORKSPACE`,
`GITSI_DEVSTACK_REPO`, `GITSI_DEVSTACK_COMPONENT`, `GITSI_DEVSTACK_IMAGE`, `GITSI_DEVSTACK_BRANCH` and
`GITSI_DEVSTACK_COMMIT`. `GITSI_DEVSTACK_DIRTY` indicates whether the build includes uncommitted source changes.
Compose files and build commands also receive `GITSI_DEVSTACK_ENV` (the selected environment) and `GITSI_DEVSTACK_ROUTES` (the
project's `routes` folder in the workspace).
Compose build directives use Docker's build cache. A project adapter image is reused when its input files,
adapter and commit match and the image ID is still available. Jobs should be idempotent.

A plan lists values by source, repository references and exact commits. `requires` and Compose startup references extend the
selection. `uses` can be selected explicitly. A remote component's local prerequisites are omitted. Tempo traces can inform
changes to the manifest and have no effect on an execution.

## Hub mode

Install Git, Docker and Compose on the hub and pair Gitsi over OpenSSH with SFTP enabled. Publish the same Gitsi build to the hub
and the edge. Install the tools required by the build recipes on the hub. Maven uses the configured repositories or its local
dependency cache and can use `JDK_<version>` to locate a specific JDK.
`devstack plan` checks tool availability on the build host. In hub mode, remote operations use the environment of the
hub's OpenSSH session, including its `PATH`.

### The hub's SSH session

From the edge, builds run in an SSH session, which differs from the hub's console. `devstack plan` reports what it cannot
use there.

- **Tools:** a folder of the account's `PATH` that goes through a link or junction (as some package managers create) may not
  be reachable. Add the real folder instead; the plan names it. To look from the edge: `ssh gitsi-hub 'Get-Command mvn'`.
- **Installations with links inside:** the plan runs `mvn -v`; if it fails there, use a copy of the installation without
  links.
- **Java:** set `JDK_<version>` on the hub to the folder of each JDK the Maven recipes ask for.
- **Docker:** Windows does not open its credential store in that session, so gitsi uses a copy of the account's Docker
  configuration without it, in `<Gitsi hub home>/docker-ssh`. Public images and logins stored in `config.json` work; for a
  registry whose login lives in the credential store, pull the image on the hub first. A `DOCKER_CONFIG` set by the account
  is used as it is.

The edge synchronizes eight repositories at a time. The hub compiles as many images at a time as half its processors, between
2 and 4; set `GITSI_DEVSTACK_PARALLEL` (1 to 16) on the hub to change it, 1 builds one after another. A Maven build gives its
turn back once it has compiled, so up to half as many images more can be in progress. Images of the same repository are always
built in turn. The output shows how long each repository, build and stage took.

`devstack up` reports stages, builds and service health checks as they run. Long activities show elapsed time, including
when the build is running on the hub over SSH. `plan`, `stop`, `debug`, `deploy`, `undo` and `follow` also report progress.
Progress goes to stderr. Use `gitsi -q devstack ...` to suppress it, or redirect stdout to capture JSON.
Maven and Docker output for native builds stays in the project's `build-logs` directory on the build host. When a command fails, the error ends with its last
lines, with the values Gitsi passed to it hidden.

An edge can run devstack without Docker Desktop. `gitsi update -publish` publishes the hub's Docker client and Compose plugin.
Gitsi verifies and caches them automatically when the edge lacks a local Compose client. The Docker engine runs on the hub.

On the hub, register the public project and import its authorized values. Replace `my-shop` and `orders` with the manifest names.

~~~powershell
gitsi devstack register --manifest .\devstack.yml
gitsi devstack config list --project my-shop --env local --service orders
gitsi devstack config template --project my-shop --env local --service orders --out C:\private\hub-values.json
~~~

Fill the template with the authorized values, then import the UTF-8 file: a JSON object or a `.env`, such as the one you already have.

~~~powershell
gitsi devstack config import --project my-shop --env local --file C:\private\hub-values.json
~~~

The template includes only missing keys for this machine. Each placeholder is `null`, and importing requires strings. An empty
template means the selected settings are present. `template` writes JSON to standard output by default, and `--out` creates a
new file. `import` accepts a `.env` or a JSON object, with `--file` or from standard input, and merges the
supplied keys into the saved settings.

`gitsi devstack config set KEY` stores one value typed at a hidden prompt (from a pipe it reads one line): the value is never an
argument, so it stays out of shell history, the process list and any chat; `config list` and its JSON show only `configured` or
`missing`.

Each variable belongs to the machine that reads it, and the manifest says which: the edge reads target addresses and the
`check` variables (`tls_name_var`, `path_var`, `transport_var`); the hub reads everything Compose interpolates and the route
`tls_name_var`; a name used by both is needed on both. On the hub, `import` stores a key only on its own machine and refuses the whole
file, writing nothing, when it holds a key that only the edge reads. On the edge you do not switch machines: with `--project`,
`config set` and `config import` keep the edge's keys in the edge and send the hub's (and any key no check names) to the hub
over the session the edge opens, with the hub operation `devstack.setvalues`. It needs the `exec` feature the other devstack
commands already need, is audited by key name, never prints a value, and the hub is asked first so a refusal writes nothing on
either side. The hub never connects to the edge: it only answers. `config list` prints `key  state  side` and, on an edge with `--project`, also the hub's keys (state only,
never a value) through the hub operation `devstack.config`; against an older hub it lists only the edge's keys and says so.

From any directory on the paired edge, enable access and start the selection. For a remote profile, list and import edge values
using that profile and enable `gateway`.

~~~powershell
gitsi policy set exec on
gitsi policy set send on
gitsi devstack plan --project my-shop --env local --service orders --json
gitsi devstack up --project my-shop --env local --service orders
gitsi devstack status --project my-shop --env local --json
~~~

Registration publishes a SHA-256 of the public snapshot. The edge downloads and verifies each revision once, and passes that
revision to the hub for validation and deployment. Register again whenever the public manifest or its declared files change.
The edge synchronizes only the selected mirror branches. The hub uses its own Docker engine, registered files and local Git
mirrors. Private values and edge target addresses stay on the machine that owns them. The default workspace base is
`<Gitsi hub home>/devstack` on the hub and `~/.gitsi/devstack` in local mode or on the edge. Set `GITSI_DEVSTACK_HOME` on the
executing machine to change the base.

The older `--manifest path` workflow uploads public files from the edge. Its `plan` uses a temporary bundle on the hub and
requires both `exec` and `send`. Both forms validate against the hub's private values. Planning leaves containers, mirrors, routing
and the applied selection as they were.

When needed, devstack starts an edge gateway within the current foreground session and authenticates it using the paired public
key. Keep that session open while the remote selection runs, or keep the destinations open on their own with
`gitsi devstack connect --project my-shop --env dev`, in another terminal of the edge: an `up` that finds them open uses them and
ends when it is done, and closing its terminal does not cut them. `connect` changes nothing on the hub; it needs a selection that
already runs, and says which destinations changed since the last `up`. When an `up` still holds the destinations, close it first:
`gitsi devstack connect --project my-shop --env dev -stop` closes them from any terminal of that edge and leaves the stack running, and
`gitsi devstack status` says whether they are open there, and in which process. Gateway administration and edge control use loopback. The destinations are
available through private hub listeners.

The hub's gateway is gitsi itself when `routing` names neither `gateway` nor `address`: recommended, as it is always the gitsi of the
hub. `up` starts it, it goes on after the terminal closes, and the first `up` or `connect` after a `gitsi update` replaces it with the
new version, which cuts the connections open through it. The proxy reaches it as `host.docker.internal`, so the hub needs Docker Desktop,
and the proxy a network that is not `internal`; if it has none, `connect_network: bridge` adds one. On a hub with Docker Engine alone,
set `address` and the gateway's own networks (`GITSI_GATEWAY_NETWORKS` in [GATEWAY.md](GATEWAY.md)).

A project can use a gateway container instead, with `routing.gateway` and an optional start command or `routing.gateway_compose`.
`gitsi update` does not reach it: `up`, `status` and `doctor` warn when it runs another version than the hub.

To move a project from its container to the hub's own gateway, take `gateway`, `gateway_compose`, `address`, `connect_network` and
the `network` of each dependency out of the manifest, run `docker stop <container>` on the hub, and then `up`: both listen on the same
port, so they cannot run at once. The destinations are cut from the stop until that `up` ends. Remove the container afterwards.

To use less of the hub, `gitsi devstack status` shows the memory and CPU of each component and of the whole stack, and
`gitsi devstack stop --service <component or selection>` turns off what is not needed now. It stays off: the next `up` leaves it off and
says so, until `up --service` names it again or the whole stack is stopped. What another selected service requires keeps running, unless `stop`
takes `-force`: then it stops too, with a warning that names what needed it.

A successful `up` adds roots to the applied selection in the same environment. In a different environment it applies the new
selection to the project's one active workspace. The existing selection serves while the hub builds the candidate, starts its
prerequisites and runs its jobs. The hub then publishes the listeners, tests and reloads Nginx, and waits for the consumer
healthchecks. It records the selection after these complete.

On first use or when adding services, Gitsi checks whether the selected Compose services already have containers outside its
applied selection. `plan --json` returns the resolved components and any diagnostics in `errors`, with exit status 1 when a
check fails. Retire the reported deployment before applying so Gitsi can record a complete rollback checkpoint. Gitsi records
the IDs of containers it stops so the next apply can retry or resume the same workspace.

Use `stop --service` to remove specific roots, or omit `--service` to stop all of them. The hub keeps shared prerequisites
running and closes listeners for retired destinations. The running edge withdraws a destination after a minute without use, and ends once none is left. Named volumes persist.
On failure during a switch, the hub restores the prior listeners, routes, and affected Compose services. `status` records the
failed stage, component when available and recovery result. After an interruption, the next `up` or `stop` finishes recovery
before it changes the selection. When the connection to the hub breaks during an edge `up`, the edge cannot know whether the
change ran: it asks the hub for its state, shows it and exits with an error, without applying again.

### Dependencies that only the edge reaches

Offer a package repository to builds as a gateway target with the consumer `build`, by exact host and port. Configure it once on
the edge, with `gitsi gateway up -id <name>` running in one terminal and these in another:

~~~powershell
gitsi policy set gateway on
gitsi gateway target add packages -address packages.internal.example:443 -consumer build
gitsi gateway config apply
~~~

The edge's gateway does not need to stay running: `devstack up` reads the applied targets. While an `up` from the edge runs, the
hub opens an HTTP proxy on its loopback, with a password of its own for that run. Connections to the offered targets travel
over an SSH session the edge opens and the edge dials them; the hub dials every other host itself. TLS stays between the build
tool and the repository, whose credentials stay where the build keeps them, so whatever runs the tool (the hub's JDK, the build
container) has to trust the repository's certificate authority; gitsi installs none, except for `build.maven` below. Each
connection is recorded in `connections.log` in the gateway folder of both machines. Whatever the build runs (plugins, tests)
can use the proxy while it lasts.

A repository behind the edge's network can present a certificate the hub's JDK does not already trust: company network gear
(a TLS-inspecting proxy, an internal CA) in that path, not the repository itself, usually causes this. Place its certificate
(`.cer`, `.crt` or `.pem`) by hand in `<gateway directory>/proxy-ca` on the hub (`~/.gitsi/gateway/proxy-ca` by default; see
`GITSI_GATEWAY_DIR` in [GATEWAY.md](GATEWAY.md)); gitsi only writes there when `setup move` copies a hub. A `build.maven` recipe then gets a copy of its
JDK's own trust store with those certificates added, for that build only; it changes neither the JDK installation nor
Windows. `build.docker`, Compose builds and `build.command` still need the image or its tool to trust it on its own.

How each build receives it:

- **`build.maven`:** as Maven settings for that run, passed with `-gs`. It replaces the installation's `conf/settings.xml` for
  the build; the account's `~/.m2/settings.xml` still applies, and a proxy defined there takes precedence.
- **`build.docker` and Compose builds:** as the `HTTP_PROXY`/`HTTPS_PROXY` build arguments, in both cases, naming the hub as
  `host.docker.internal` (Docker Desktop). A Dockerfile whose tool ignores those variables translates them itself.
- **`build.command`:** as `HTTP_PROXY`/`HTTPS_PROXY` in its environment. A command that builds an image passes them on,
  replacing `127.0.0.1` with `host.docker.internal`.

Base image pulls are done by the Docker engine and do not use it. `devstack watch` and `devstack test` have no proxy.

#### A proxy that outlives one `up`

An edge with the VPN can keep its proxy open on its own: `gitsi devstack proxy` (foreground, Ctrl+C closes it; policy `gateway`).
While that session lives, the hub records the proxy in a private file next to its gateway data, and `gitsi devstack debug` and
`follow` run on the hub use it. `gitsi devstack proxies` (hub) lists the open ones. Without `--via`, the only open proxy is used,
none means a build without proxy, and several make the command stop and list them; `--via <edge>` picks one and `--no-proxy`
skips it. The file goes away when the session closes, and records whose port no longer answers are deleted.

### Deploy a local branch from an edge

From the service's repository, on any edge:

~~~powershell
gitsi devstack deploy --project my-shop --service orders-api
~~~

The hub builds what you have, commits that were never pushed and uncommitted changes included, and replaces that service. Nothing is
pushed to the origin, no port is opened and no tunnel stays. It works for a service of any technology. It needs what `debug` needs: a
stack that ran `up` once, a branch that starts from a commit the hub's mirror has, and the features `exec` and `send`. Your copy does not have to be up to date with the mirror, so an edge without access to the origin can use it.

`gitsi devstack status` marks the service as `(local copy)` with your branch, commit and machine, and an `up` leaves it as it is.
`gitsi devstack undo` restores the previous deployment and `gitsi devstack follow` returns the service to the shared branch.

### Debug from an edge

`gitsi devstack debug`, `undo` and `follow` also run on an edge, from the service's repository (or with `--project` and
`--service`). The hub does the work; the edge sends no script:

1. The edge sends the names its repository goes by (folder, remotes, `gitsi.devstackRepo`) and the hub picks the service; with
   several candidates the edge asks you, or tells you to pass `--project` and `--service`.
2. For `debug`, the edge takes the commit where its history meets the hub's mirror of the branch and a `git diff --binary` of
   everything else (commits after it, staged and unstaged changes, new files that are not ignored; the index of your repository is
   not touched). It goes to the hub's mailbox (at most 32 MiB, feature `send`).
3. The hub recreates that commit from its mirror in `patches/<edge>/<repo>`, applies the patch, builds it and replaces the
   service, with `--via`/`--no-proxy` as above. If your history shares no commit with the mirror it says to rebase onto
   `origin/<branch>`.

4. The edge opens a tunnel from `127.0.0.1:<port>` on its own machine to the debugger's loopback port on the hub (the same port
   when it is free here, else the next one the system gives; it is printed). The IntelliJ Remote JVM Debug configuration is written
   in the repository with that local port when it has an `.idea` folder (or with `--idea`). The tunnel stays in the terminal: if
   it drops it is reopened after growing waits and the message says so, so the IDE only has to reconnect. Ctrl+C closes the
   tunnel and nothing else: the service stays deployed until `undo` or `follow`. `--no-tunnel` skips it; `--json` prints the
   result and does not hold a tunnel.

If the answer is lost the edge shows the hub's state and does not run it again. Every use is in the audit log.

### What an up would change

`devstack plan` compares the selection with the containers that run on the hub and lists only what an `up` would touch, with the
reason. It writes nothing.

~~~text
my-shop (dev): 2 to change, 41 unchanged

 Changes (2)
   orders-api  recreate  variables ORDER_LIMIT
   payments    build     build inputs changed: revision
~~~

| Action | What `up` does |
|---|---|
| `build` | builds the image (a new commit, or another build input) and replaces the container |
| `recreate` | replaces the container: its configuration, mounts or image changed, or it was replaced by hand |
| `start` | starts a container that is missing, stopped or unhealthy |
| `run` | runs an initialization job |
| `stop` | stops a service that left the selection |

Reasons name variables and mount paths, never values. What cannot be compared counts as changed. `-all` adds every selected
component with its destinations and required values; `--json` always has them, and the comparison in `changes`.

### Incremental up

What is deployed keeps its commit: editing a value or a file never brings other people's changes with it.

~~~powershell
gitsi devstack up                             # only your changes; each repository keeps its commit
gitsi devstack up -update                     # also the new commits of every branch
gitsi devstack up -update -only orders-api    # the new commits of this service's repository only; -service says what is deployed
gitsi devstack plan -update                   # what that would change
~~~

A repository that was never deployed in this environment, or whose branch changed in the manifest, is taken from the tip of its
branch. After a failed `up`, the next one tries the same commits. When the hub's mirror has other commits, `up` ends by naming
the repositories. This needs 3.9.0 on the hub and the edge; with an older one every `up` brings the new commits. In local mode,
`up` always builds what the clones have.

For the commits it brings, `up` compares the origin branch with its mirror on the hub. Matching tips are reported as up to date
and require no object transfer. A changed mirror branch is confirmed again after synchronization.

The hub records build inputs and the Docker image ID for each completed build, even if deployment later fails. When the
inputs and image match, the hub skips the build. After a rollback, it can reuse a completed image that Docker still has by ID.
The console reports reused and built image counts, elapsed times, and a reason for each rebuild.

For native recipes, Gitsi tracks the selected repository commit or worktree, the recipe, its Dockerfile and named assets,
and relevant tool settings. List other files or directories that affect the artifact in `build.inputs`. List any additional
environment variables read by the builder in `build.env` to include their effective values in the fingerprint. For Compose
builds, Gitsi tracks the resolved build settings and a local context. Compose builds with external contexts or opaque inputs
always go through Compose. Mutable image tags and unpinned external package dependencies should be pinned or represented by
a declared build input when a refresh must invalidate reuse.

Keep runtime-only Compose files and variables out of native build inputs. For example, if a Java recipe lists a shared
Compose file and the Dockerfile, remove the Compose entry once you have verified that the recipe uses it only for runtime.
The native Maven and Docker recipes already track their Dockerfiles.

`up` makes the comparison that `devstack plan` shows and deploys only what differs: it builds, recreates or starts those
components, and does not touch the rest, not even to check it. Its output names each one with the reason. It always activates and
verifies the listeners for the current edge, and warns when a service it left alone stopped in the meantime. Everything is rolled
out when there is nothing to compare with (the first `up`, or one that continues a failed one with `-keep-on-failure`), when
Docker cannot answer, and with `-force`. Valid images are reused in every case.

In a registered project, a file or folder that a service mounts read-only (and a Compose `configs` or `secrets` file) is mounted
from a copy named after its content. Editing it recreates the services that mount it; editing anything else recreates none. A
service that mounts a whole folder of the project is recreated by any edit in that folder, even to a file it never reads: gitsi
cannot know which files a container reads. `plan` and `up` name the files that changed (`mounts /etc/nginx/conf.d (changed:
compose.yml)`); when one the container does not read shows up there, mount the files or subfolders it reads instead of the folder.
Check first what the container reads: a file left out is simply missing inside it (`doctor` warns when a mounted source does
not exist on the hub). Writable
mounts, and folders that hold links, still come from the registered revision and are recreated with each one.

An initialization job runs again when its own definition (its values and mounts included), its image or the environment changes.

### One operation per project

A project's workspace takes one operation at a time (`up`, `debug`, `deploy`, `undo`, `stop`, `follow`...). A second one stops at once with
"another operation is deploying <project> (<who>, since <time>)"; run it again when the first one finishes.

### Build edits from the hub

After the first edge `up`, `gitsi devstack checkout --project my-shop --service orders-api` creates an editable copy from
the hub mirror and prints its directory. Use `--path` to choose its location. Gitsi preserves existing directories.

From the service's Git working copy on the hub, run these commands in order as you develop.

~~~powershell
gitsi devstack debug --project my-shop
gitsi devstack undo --project my-shop
gitsi devstack follow --project my-shop
~~~

A working copy holds files and symbolic links that point inside it (a `..` only at the start of the target). Another Git repository left inside it (an untracked clone) is
left out, with a warning. Checked out submodules are not supported: `git submodule deinit <path>` leaves one out, as a build from
the mirror does.

Gitsi identifies the repository from the working copy and picks the service if the match is unique. `debug` builds the uncommitted
source and replaces that service. The debugger listens on hub loopback. Gitsi creates an IntelliJ Remote JVM Debug configuration
when the worktree has an IntelliJ project. Add `--idea` to create the configuration explicitly. Select that configuration in
IntelliJ, place a breakpoint, attach, then run the application query from another terminal or the browser.
Gitsi checks Docker's published loopback port before recording the debug deployment.

`undo` restores the previous service's exact image and Compose settings and holds that deployment. `follow` builds the latest
mirrored revision, removes the debugger and resumes automatic updates. A failed change restores the previous deployment.
Adding services with `up` in the active environment preserves the held service's image, Compose settings and debugger port.
`follow` uses the settings recorded by the last successful `up`. Use it before applying changes to the held service's image,
Compose identity or a shared resource the held service still needs.

`gitsi devstack test --project my-shop` runs the service's tests (`mvn test` with the recipe's JDK) in that working copy and
prints Surefire's totals and failures; the full output stays in the workspace's `build-logs`. `--test FooTest#bar` narrows it.
It builds no image and deploys nothing. The service must be in the applied selection and have a Maven build.

After the edge has mirrored the selected branches, the hub can iterate on a local Git working copy. Run these commands from
the project manifest's directory on the hub. Use a repository name from the manifest and the path of its editable clone.

~~~powershell
gitsi devstack plan --env local --service orders --worktree "orders-api=C:/work/orders-api"
gitsi devstack up --env local --service orders --worktree "orders-api=C:/work/orders-api"
~~~

Gitsi snapshots tracked files and untracked files that Git includes, including uncommitted edits. The build runs against that
snapshot. The plan and status record the local branch, HEAD commit and a digest of the source files. Other selected repositories
use the hub's existing mirrors. Supply `--worktree` on each apply that should use local edits. Build tools still need their
dependencies and base images available from their caches or configured registries.

### Follow mirror updates

On the edge, enable `gitsi config set watch.mirror on` and keep `gitsi watch` running. It checks the registered origin branches
when it starts and every 10 minutes. Run `up` from the edge to register new selected branches in the mirror.

After a successful `up` with this Gitsi version, run this on the hub for the profile you want to watch.

~~~powershell
gitsi devstack watch --project my-shop --env local
~~~

The hub checks the selected mirror refs every 15 seconds. When a ref advances, it builds the affected components and applies them
using the saved Compose configuration. A failed build or healthcheck keeps the previous selection. The watcher tries a new mirror
revision when it arrives. Restart the watcher to retry a failed revision after fixing its prerequisites.

An applied build from `debug`, `deploy` or `--worktree` stays active when its configured mirror branch advances. The watcher prints the new
commit and records it in `devstack status`, including advances that arrive between deployment and the first poll. Updates to
other selected services continue to apply. Use `follow` to release an individual service back to the mirror.

## Development tests

Run the isolated Docker and Windows OpenSSH tests from the Gitsi source checkout.

~~~powershell
$env:GITSI_E2E_DEVSTACK_DOCKER = '1'
go test ./internal/devstack -run '^TestDocker' -count=1
pwsh -NoProfile -File .\scripts\e2e-ssh.ps1 -Run 'TestDevstack.*ThroughRealOpenSSH|TestGateway.*OpenSSH'
~~~

The Docker tests cover a JVM breakpoint during an HTTP query, local worktree and mirror revisions, image recovery, and gateway
network preparation. The SSH tests cover registered project discovery, per-machine settings and retirement of edge listeners.
The mirror test starts a clean fixture on an edge with no Docker installation on `PATH`. It uses the published Docker client,
an HTTPS Git origin and real OpenSSH. A second `up` reuses the healthy container. After the edge mirrors a new commit, the hub
builds it with the origin stopped and preserves the named volume.

To exercise recovery across Nginx, the gateway container and an edge connected through OpenSSH, build the gateway test image
and run the cutover case. The test serves a request during a failing build, checks recovery after an unhealthy consumer, and
verifies that returning to local removes the remote listeners.

~~~powershell
docker build -f examples/gateway/Dockerfile -t gitsi-gateway-e2e .
$env:GITSI_E2E_GATEWAY_IMAGE = 'gitsi-gateway-e2e'
pwsh -NoProfile -File .\scripts\e2e-ssh.ps1 -Run '^TestDevstackCutoverThroughRealOpenSSH$'
~~~

To verify an upgrade between two Windows builds over the disposable SSH server, provide the executable paths and run the update
subtests. The test publishes into its temporary hub and compares the downloaded edge executable against the candidate hash.

~~~powershell
$env:GITSI_E2E_UPGRADE_FROM = 'C:/test/gitsi-previous.exe'
$env:GITSI_E2E_UPGRADE_TO = 'C:/test/gitsi-candidate.exe'
pwsh -NoProfile -File .\scripts\e2e-ssh.ps1 -Run '^TestThroughRealOpenSSH$/^update'
~~~

Compatibility with the previous major version: with `GITSI_E2E_UPGRADE_FROM` set to a 1.x build (built from its tag), the
same subtest checks that a 1.x edge updates from a 2.0 hub. `GITSI_E2E_OLD_HUB` set to a 1.x build puts it on the temporary hub
and checks that a 2.0 edge refuses it, naming the hub's version:

~~~powershell
$env:GITSI_E2E_OLD_HUB = 'C:/test/gitsi-1.9.0.exe'
pwsh -NoProfile -File .\scripts\e2e-ssh.ps1 -Run '^TestThroughRealOpenSSH$/^an_edge_on_2.0'
~~~

## Retention

After each change the hub keeps the build checkouts of the applied and previous commits, and the project snapshots that
are current, previous, or still referenced by a container or the applied state. Older ones are removed, except the snapshots in which
a container wrote something, in a folder that its service mounts from the project to write in: `up` names each one once, and it is yours to delete (a named volume avoids it). The edge keeps the
two newest registered revisions it downloaded. The hub also removes, after a week, the trees it prepared from an edge's
uncommitted changes (`patches/<edge>/<repo>` in the project's workspace); a deployed build never depends on them.
