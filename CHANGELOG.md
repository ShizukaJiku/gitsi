# Changelog

All notable changes to gitsi are documented here. The format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/)
and the project uses [semantic versioning](https://semver.org/spec/v2.0.0.html).

## [5.4.1]

### Fixed
- `uninstall` warns, before asking and with `-dry-run`, that it deletes what `gitsi send` left waiting for the hub, and how to send it first (#329).
- `devstack stop` and the rollback of a failed `up` no longer say that the gateway is not running when one of an earlier gitsi runs there: they
  warn that, if it is this hub's, its destinations stay open until it is stopped, or until the next `up` once it is updated (#329).

## [5.4.0]

### Changed
- The gateway proves that it is this machine's before the CLI sends it anything (#324): another program that took its port gets neither the
  control key nor an edge's token. With a gateway of an earlier gitsi that had been replaced by a newer one, the message says to update it.
- `devstack up` warns when a service writes in a folder of the project: what it writes stays in that revision, and the next edit of the
  project starts without it. A named volume keeps it. A revision deployed by this version, where a container wrote
  something, is no longer deleted (#321).
- On a Linux or macOS hub, a job lasts while anything it started goes on, as on Windows, and `job stop` ends all of it (#319).
- `job logs 2`, `job get 2` and `job stop 2` are the job that the last `job ls` showed as 2, for an hour, although the hub deleted another one since (#319).

### Fixed
- `watch`: a long reaction (`auto_take`, `auto_update`) no longer stops the shared clipboard, and one left undone when watch stops is done by
  the next one, also after a cut connection or a killed process. Bridge repositories in git's reftable format are watched, and the new ones do not use it (#317).
- `run -repo` and `job start -repo` carry what is only staged: ignored files added with `git add -f`, and executable bits on Windows (#319).
- `devstack up` is no longer refused while a service held by `debug` or `deploy` shares its image with another component (#321).
- `setup hub -user` with an account other than the one that runs it warns that the edges will not find the hub's configuration, and says how to
  prepare it (#326).

## [5.3.3]

### Fixed
- `setup hub` (#326): admitting one more edge keeps the port the hub uses when `-port` is not given, and refuses a `-user` or a `-port` that
  would lock out the edges already admitted.
- `uninstall` on a hub does not report as failed the removal of a firewall rule or a shell setting that is not there.
- The firewall rule is changed in place: a failure no longer leaves every edge out, nor makes the next run forget them.
- `setup hub` keeps the other settings of OpenSSH in the registry, does not say "Done" with `sshd` on its earlier configuration, replaces
  the directives of `sshd_config` also in lower case, and refuses folders that no edge could use before changing anything.
- `gitsi update` on an edge gets the version the hub announces, not an older copy left from when that machine was the hub before.
- `setup edge` again with the same hub keeps the port and the key that are not given, and git keeps the tunnel. The commands that gitsi
  prints to pair carry `-port`.
- Without a terminal, `setup edge` prints what to run on the hub also when it does not answer; and it tries the tunnel when another machine
  has the hub's address on the network.
- `setup edge` says when a `Host *` of `~/.ssh/config` would keep git from the hub, and, on a former hub, that its edges can still log in;
  `setup hub ls` and `rm` work there.
- `setup key` does not change the key again while the one before the last still logs in to the hub, and a different host key is noticed
  on a line of `known_hosts` with several names.

## [5.3.2]

### Fixed
- `gateway` (#320): a port that another program took leaves only its listener out, which `gateway status` says, instead of stopping every
  project, and opens when the port is free; a listener goes on after a temporary failure of the system.
- A build proxy that is being recorded is no longer deleted by who lists them, one that was killed does not come back to life when another
  program takes its port, and one that cannot be recorded says so on its edge.
- `gateway edge trust` and `gateway status` say when the gateway that runs is another one, such as a container's, instead of "not running".
- `listener list`, `listener show` and `gateway status` show the target and the revision that each listener uses.
- An edge whose connection was cut, or whose hub has no gateway running yet, does not say that the hub refused it, and tries again sooner.
- A check with `expect` answers of different lengths does not fail with a healthy server.
- The build proxy passes the query of a plain http address as it came.
- A connection cut in the middle of a line says so, instead of blaming text printed by the remote shell.
- `devstack` (#321): `up` creates again a container that is unhealthy, also when what changed is what repairs it; a previous image that was
  deleted no longer leaves every later command failing; and `stop` works with the gateway stopped.
- `devstack status`, `doctor` and `connect` say which port of the hub is taken and by what error, instead of asking to connect the edge again.
- An initialization job that was cancelled no longer goes on beside the next one.
- A service waits for what answers behind a `virtual` component it requires.
- `devstack watch` leaves alone what `up --keep-on-failure` kept, `plan` counts it, and `undo` hides the private values in the logs.
- A build does not take the test jar, uses the `MAVEN_ARGS` of the environment, and finds the trust store of Java 8.
- Two components with the same image are no longer built again on every `up`, two `debug` or `deploy` at once do not mix their sources, and
  what a kept attempt started is stopped when it is no longer selected.
- `job get` of a `-repo` job says when another run replaced the folder, instead of bringing that one's result.
- `config import` reads a quoted value with a comment after it, and moving the hub keeps apart the files of two environments that have the
  same name.

## [5.3.1]

### Fixed
- `watch` announces everything once and only what is new (#316): the same file sent again, an item that was first for another machine, a
  notice whose file was in use, branches with accented letters or `# + @ , =`, and what the new folders hold after `config set home`. It no
  longer repeats old jobs when there are over 500, nor announces another hub's as new after pairing with it, nor a branch that git was
  packing or updating at that moment.
- A long automatic `take` or `update` does not end a healthy session of `watch`.
- Turning automatic updates on installs the version already announced.
- After an operation without an answer, the next command does not wait for the same dead connection; and when the hub's gitsi or
  configuration changes, `watch` opens again the connection that carries the commands.
- `gitsi edges` does not show as disconnected an edge that has just connected again.
- An edge starts the hub's gitsi also when its `config.home` has accented letters.
- `send` (#318): sending the same thing to a second machine no longer cancels what the first had not taken yet, two edges that upload the same
  at once do not mix their recipients, and an item that was being removed is stored again instead of only saying "Sent".
- `send -to` from an edge refuses a machine that the hub does not know, and the one that sends.
- `send` of a folder says how many links it leaves out, and packs files that are being written, such as an open log.
- `take -clip` copies a text that is not UTF-8 as a file, since the clipboard would change it; outside Windows it does not label a .jpg or
  .gif as PNG. `take` writes the file to disk before the hub's copy goes, and a failed one does not delete what another received.
- Closing the window of `svc up` closes its tunnels; a download notices within a minute and a half that the network went; closing a
  connection does not wait for its tunnel command; and with OpenSSH 8 hub paths with parentheses can be downloaded.
- `run -cwd` with a folder that does not exist fails on a Windows hub, instead of running the command in another one (#319).
- `run -repo` and `job start -repo` do not run the project's `pre-push` hook; `-get` refuses what another run has replaced; and a job in a
  subfolder of the working clone protects it. A clone that the retention could delete only in part no longer makes later runs fail.
- `sync` on the hub never pushes to the target repo on its own, only to the hub's, as on an edge; `git push` does it.
- `share`, `repo get`, `sync`, `publish` and `repo status` take the options in any order and refuse arguments they would ignore.
- `publish` sends a commit whose only change is its message.
- `share` says when some tag was not sent, and does not take a shallow clone for another project; `status` on the hub knows a clone of the
  hub's repo; and when the target repo does not answer, the hub is not blamed.

## [5.3.0]

### Added
- After `gitsi update`, `gitsi agent open` starts again by itself with the new version, in the same terminal, as soon as no command is
  running: nothing is cut and there is no need to open it again. With `-ask` it only says so.
- `gitsi agent open` follows the hub when it changes machine, instead of trying the previous one until it is closed.
- A devstack component can name in `reads` the files of its repository that take variables: `plan`, `up` and `doctor` warn about each
  `${NAME}` without a default that the container does not receive, which nobody declared. (#311)
- The window of `devstack up` or `connect` and `devstack proxy` say when gitsi was updated and how to change version when it suits you.

## [5.2.0]

### Added
- `gitsi devstack deploy` builds on the hub the branch you have on your machine, pushed or not, with its uncommitted changes, and
  replaces its service: `debug` without the debugger, its port and its tunnel, for any technology. `status` says which branch, commit
  and machine it came from. (#309)
- `gitsi devstack stop --service X -force` stops X although something that keeps running needs it, says what, and leaves it off until an
  `up` names it. (#285)

### Fixed
- What `devstack stop --service X` turned off in one environment no longer stays off when another environment starts.
- `gitsi devstack doctor --manifest` asks the hub too, so it finds what `up` would: a problem in the Compose files, a missing tool or
  value. When the hub cannot be checked, the first line says so. (#310)
- `doctor` shows the reason Compose gives and the files it read, instead of only "invalid effective Compose configuration". (#310)
- `up` warns, as `doctor` does, of a destination whose certificate the containers will refuse.
- `doctor -ca-out` adds to the file instead of replacing it: the authorities already there are kept.
- A variable of `trust` that a dependency also sets is reported, and an `up` that cannot write the authorities stops.
- `doctor` warns again of a missing Java truststore whose name has no extension, such as `cacerts`.
- With `always` in the manifest, `up` after stopping the whole selection by name starts it again.
- What `devstack stop --service X` turned off stays off after `gitsi move here`.
- `up` and `connect` no longer replace a gateway of another version that you run yourself (`address` in `routing`): they warn.
- Two projects that use the hub's own gateway and name a dependency the same get different ports. The derived ports of those projects
  change once: the next `up` creates the listeners again.
- A project can move from a gateway container to the hub's own gateway: `up` says which container to stop when it holds the port, and
  no longer fails because the stopped one does not answer.
- After the hub changes machine, `mirror sync` no longer reports as up to date a branch that the new hub lacks, when the first cycle was
  about another branch of the repository.
- `up` and `plan` say more of a container they recreate or start although nothing changed in the project: that it is from an earlier
  deployment, which of its variables differ, and when and how it stopped. The help of `-only` says that it limits only the commits. (#313)
- `up`, `stop` and `connect` wait for a `connect` of the same machine that is still opening the destinations, and say so, instead of
  failing after 10 seconds with "another operation is deploying selection".
- `watch` waits, when it ends or restarts, until it has removed what lets other commands use its connection.
- The help of `config import` says that it accepts a `.env`, not only JSON. (#312)
- `gitsi devstack debug` from an edge whose copy is behind the hub's mirror works without fetching the origin first.
- Two devstack projects that need the same gateway port say how to solve it instead of only "duplicate listener address".
- Cancelling `devstack up` or `run -repo` while git wrote the hub's working copy no longer makes every later one fail with
  "Unable to create index.lock: File exists".
- `gitsi check` on a Linux or macOS edge no longer warns that its ssh is not Windows' OpenSSH, and says that it does not check the
  listening ports instead of approving them without having read them.

## [5.1.0]

### Added
- `gitsi devstack status` shows the memory and CPU of each component, and what the stack uses of the memory Docker has; `usage` in
  `--json`. (#303, #285)
- A devstack needs no gateway container: with neither `gateway` nor `address` in `routing`, the hub's gateway is gitsi itself. `up` starts
  it, it goes on after the terminal closes, and the first `up` or `connect` after a `gitsi update` replaces it with the new version. (#301)
- `up`, `status` and `doctor` warn when a project's gateway container runs another gitsi than the hub. (#300)
- `gitsi devstack stop --service X` is remembered: `up` and `plan` leave X off and say so, until `up --service X` starts it again. (#303)

- `trust` in the manifest: a file of certificate authorities that gitsi mounts in every consumer of a remote destination, as PEM and as
  a Java truststore, with the variable that makes each technology read it. (#302)
- `doctor` and `up` warn, by name, of a destination whose certificate comes from an authority that is not public, and
  `gitsi devstack doctor -ca-out <file>` writes the authorities from the edge that reaches them. (#302)

### Changed
- The README says how to keep double quotes in a script that Windows PowerShell 5.1 runs. (#307)
- `connect` names the selection it serves and the destinations it opens, and `up` and `connect` say, when they end, that the stack is left
  without its destinations and the command that opens them again. `up` also says it when another terminal holds them. (#305, #306)
- A devstack command that takes no `-service` says which ones do. (#305)
- The warning about a missing truststore covers any variable that names a certificate file in a bind mount, not only `JAVA_TOOL_OPTIONS`.

### Fixed
- The hub's gateway that `up` starts from an edge no longer ends with the SSH session that started it. A machine that stops being the hub
  stops it.
- `gitsi devstack stop --service X` no longer stops what `always` includes in every selection.

## [5.0.6]

### Added
- `gitsi devstack connect -stop` closes the remote destinations another terminal of the edge keeps open, without stopping the stack;
  `gitsi devstack status` says that they are open and in which process, and `up` says how to close them. (#299)
- `gitsi devstack plan`, `up` and `doctor` warn about what a service mounts from the project and the manifest does not include, which the hub
  never receives. (#296)

### Fixed
- A mirror asked for with another form of the same URL (final `.git` or slash, host in capitals) is no longer a conflict; a real one shows both
  URLs. (#297)
- `gitsi gateway` commands name the Docker container or program that holds the control port, and tell another gateway of gitsi apart from any
  other program. (#298)
- An agent session is no longer forgotten by the hub, until it is opened again, because the hub was too busy to answer for a second.

## [5.0.5]

### Fixed
- `gitsi mirror sync` and watch push again what the hub lacks after it changed machine from an older copy, instead of "up to date". (#291)
- A branch deleted in its origin no longer stops the mirror of the repo's other branches; the error says how to stop following it. (#292)
- `gitsi devstack up` and `connect` show the error of asking the project's gateway about the edge, instead of "has not connected". (#294)
- Automatic clipboard sharing also leaves out a password copied at the very moment it reads the clipboard.
- `gitsi svc up -docker` also opens the ports Docker shows as a range (`9000-9001`). (#293)

## [5.0.4]

### Added
- `gitsi send` leaves out of a folder what its `.gitsiignore` lists (one `-exclude` pattern per line) and says how much. (#286)
- `gitsi gateway edge trust` reads the key from the input (`-public-key-file -`) and works while the gateway is not running, so an edge is
  paired with one command; an edge the hub does not accept shows why, and that command. (#283)

### Fixed
- `gitsi devstack plan` and `up` show git's own error when a repository's origin cannot be read, and tell it apart from an origin without the
  branch. (#281)
- `gitsi gateway up` says what holds its port (another gitsi gateway, or which program) and which port is free, and leaves the reason in
  `gitsi gateway logs`. (#282)
- `gitsi devstack stop -service X` says that X was not stopped, and what needs it, when another selected service keeps it running. (#285)
- A finished job no longer shows as running for an instant when two commands ask for it at once, which could refuse a `run -repo`.
- `gitsi devstack up` and `connect` say why the project's gateway does not see the edge, instead of "has not connected": usually the hub sends
  the edges to another gateway (`GITSI_GATEWAY_CONTROL`). (#288)
- A project file that the manifest names and does not exist is reported with the part of the manifest that names it. (#284)
- An item whose removal was cut short on the hub can be sent again: the upload failed with "Access is denied" for a day or more. (#287)
- A damaged item in the mailbox no longer keeps the ones after it from being taken; `gitsi take` on the hub goes on after an item that fails,
  as on an edge. (#287)

## [5.0.3] - 2026-12-23

### Added
- The tray menu works with the keyboard: Ctrl+Shift+Alt+G opens it from any program (`gitsi config set watch.menu_hotkey <keys>` changes
  it), and the first letter of an entry, underlined then, chooses it. (#275, #276)
- The tray menu lists the devstacks applied on the hub, on the hub and on the edges; one opens as a text file with all its components.

### Fixed
- Tunnels start again with an OpenSSH client older than 9.5, which refused an option it does not know. (#280)
- `gitsi devstack` with a project the hub does not have says so and names the registered ones, instead of a file that does not exist.
- The tray icon, its menu and the message dialogs looked blurred on a scaled display: they are drawn in the monitor's own pixels. (#278)
- A git error starts with its reason, so tables and `watch` no longer cut it off after the command. `watch` does not report a mirror cycle as
  failed because it was quitting or restarting, and says when one passed its 30 minutes. (#279)

## [5.0.2] - 2026-12-23

### Fixed
- When the record of the copies between machines (`copies.json`) was damaged, gitsi forgot which mailboxes set aside may be only on that
  machine, and they would have been removed after 7 days. Everything set aside there is kept now, and `gitsi status` names it.

## [5.0.1] - 2026-12-23

### Fixed
- Each change of hub left a copy of the mailbox (`mailbox.before-<date>`) on the machine that was the hub, for good. It is removed 7 days
  later, by itself or with `gitsi clean`. One with items that may be only on that machine stays until you delete it, and `gitsi status`
  names it.

## [5.0.0] - 2026-12-23

Any prepared machine can become the hub, and what the edges hold and send survives the change. Update the hub first and then every edge:
a hub and an edge of 4.2.0 keep working with 5.0.0, but changing the hub's machine needs 5.0.0 on all of them.

### Added
- `gitsi setup hub -reserve` prepares an edge, once and as Administrator, to become the hub. It stays an edge, with its SSH server on
  for the hub and the edges the hub admits. `-reserve -off` ends it. `gitsi check` there looks at what it needs.
- `gitsi move here`, on a prepared machine, makes it the hub and the hub one of its edges: repos, projects with their private values,
  mailbox, aliases and the running devstack with its images (its volumes start empty). `-force` takes the place of a hub that is lost,
  with the last copy; when that machine is back it becomes an edge by itself and sets aside what only it has.
- The hub keeps a copy of what it holds on each prepared machine, every 15 minutes, while any edge runs `gitsi watch`. `gitsi status` says
  how old it is.
- The edges follow the hub to its new machine by themselves, after checking its host key, and so do their clones.
- `gitsi machines` lists the hub and its edges, and `machines rename` gives one an alias that `send -to`, `agent run -edge`, `devstack --via`,
  `connect` and `setup hub rm` take.
- `gitsi connect <machine>` opens the shell of any machine prepared to be the hub, also when the hub is off.
- `gitsi send` keeps what it could not send because no hub answered, and it goes with the next send, with `gitsi send -queued` or by itself
  while `watch` runs. `-queued -list` and `-queued -rm` show it and discard it.
- A threat model in the security review guide, and what to expect between versions (`docs/DECISIONS.md`, D60).

### Changed
- `gitsi setup move` only copies.
- `gitsi check` on the hub starts with gitsi's version, and on both machines says that the report has user and machine names.
- `gitsi edges` leaves the help; it still works. `gitsi machines` covers it.

### Removed
- `setup move -finish` and `-undo`: `gitsi move here` does it, and going back is the same command on the other machine.

### Security
- `gitsi watch` wrote a text that another machine copied as private through a way that cannot mark it, so Windows kept it in the
  clipboard history.
- `gitsi setup hub` that failed halfway on a new machine left the SSH server in automatic start with its stock configuration, which takes
  passwords: the next restart of Windows opened it.
- The devstack's output could show part of a private value when another private value was contained in it.
- `gitsi setup key -retire-old` names the machines where the old key still logs in.
- `gitsi uninstall` on a hub no longer brings back the `sshd_config` from before gitsi, which may take passwords, while `sshd` still runs.

### Fixed
- Saving the configuration keeps the settings that a later gitsi wrote.
- `gitsi setup hub` without options and the installer say to start on the edge.
- What gitsi started from an SSH session of Windows could never end: the copies to a prepared machine and `gitsi move here` waited for good.
- A copy made while another program held the clipboard for longer than a moment was not sent.
- `gitsi setup hub rm` ends the copies to a reserve whose key was registered under its address, and says it when it cannot tell which
  machine had the key it removes.
- When a machine becomes the hub, or stops being it, and git's configuration is in use at that moment, a later command makes the clones of
  that machine follow the hub.
- The block of `~/.ssh/config` made an `ssh` older than 10.1, as the one of Windows, refuse to start for any host but the hub. On an edge
  paired before, once: `gitsi config set hub.alias gitsi-hub` (or the alias it has) writes it again.

## [4.2.0] - 2026-12-22

### Added
- `gitsi connect` opens the hub's shell in the edge's terminal, through the hub's address or its tunnel. It needs the `exec` feature.
- `gitsi edges` also works on an edge: it shows whether the hub answers and which edges are connected to it. It needs a hub of this
  version.

### Fixed
- What stays connected to the hub (`watch`, `agent open`, `devstack connect`, `gateway up`) uses a tunnel or an address set after it
  started. It kept the way it had started with, so away from the hub's network it never reconnected until someone restarted it.
- `watch` and `agent open` go on when another machine has the hub's address on the new network and the hub has a tunnel, and while
  the hub's name does not resolve; they ended.
- `svc up`, the tunnels opened from the tray and `devstack proxy` reconnect when the network drops; they ended. Turning their feature
  off with `gitsi policy` stops them from reconnecting. The tray says when a tunnel drops and when it is back.
- `svc up` says so when another program uses a tunnel's local port.
- On a network where another machine has the hub's address, `watch` stays in the tunnel; it left it and ended.
- `job logs -f` goes on from where it was when the network comes back.

## [4.1.0] - 2026-12-22

### Added
- `gitsi update` on the hub installs the latest GitHub release, after checking its SHA256, and publishes it for the edges, with the
  gitsi of every other system the hub already publishes. `gitsi update -check` there says whether there is a newer release. The edges
  still update from the hub and need no internet.

## [4.0.1] - 2026-12-21

Fixes from an audit of the whole repository. Hubs and edges of 4.0.0 keep working with this version.

### Security
- The edge checks every mailbox item the hub sends (name, id, kind, encoding) before it uses them in local paths; it leaves an
  invalid one out of the list with a warning and refuses to download it. A damaged or compromised hub could make `take` write outside
  the receiving folder, and `take -clip` of an item with a crafted id could empty a folder outside the clipboard folder.
- `setup hub rm` and `uninstall` keep the hub's authorized keys file restricted; rewriting it left it with its folder's permissions.
- `uninstall` on a hub set up with `setup hub -user` for another user removes the edges' keys of that user too; it left them authorized.

### Fixed
- `take` and `discard` accept item numbers above 999, and digits that are no item's number can be the start of an id.
- `take -clip` of a `.bmp`, a damaged image or one too large for the clipboard copies the file instead of failing.
- `send` of a folder named through a symbolic link or a junction sends its content; it sent an empty folder without a warning.
- `setup key -retire-old` refuses a copy of the key in use, which removed the edge's only access to the hub.
- `setup edge` works with a hub whose name starts with `ssh-`, `sk-` or `ecdsa-`; its host key was reported as invalid.
- `setup hub ls` and `setup hub rm` look at the keys of the user the hub admits, not of the one running them: `rm` left the key authorized when `setup hub -user` had named another user.
- `setup hub` puts the previous configuration and firewall port back, and starts sshd again, when it cannot restart with the new one (its port is taken, for instance).
- `setup hub` puts the firewall back on the previous port when sshd refuses the new configuration: edges could not log in again.
- `setup move -finish`: the new hub no longer gives new mailbox items the numbers of the ones that were moved, and its own items that had one get another.
- A plain HTTP answer without a length no longer stalls a build that goes through the edge's proxy.
- With the clipboard shared, copying on both machines at once no longer blocks `watch` for up to 2 minutes and reports a failed send.
- While `watch` runs, quick commands (`repo list`, `job list`...) stop getting answers from the hub's old gitsi and configuration after either changes.
- `devstack` commands that synchronize mirrors save and report the repos that reached the hub when another one fails; `mirror ls` showed them out of date.
- A build that fails no longer lets another one start before the rest are cancelled.
- A devstack working copy refuses a symbolic link that leaves it through another link.
- A devstack check with an empty `expect`, which passed whatever the server answered, is refused.
- gitsi no longer buffers without limit when the other side sends a line that never ends.
- After a network cut, `watch` no longer says the build proxy was lost while a newer session of it works.
- The gateway keeps the last 50 configuration revisions, and the older ones a target is still offered with, instead of all of them.
- `docker` setup, `uninstall` and starting the gateway work from a folder with a typographic apostrophe in its name.
- `watch` shows notices with a long name or non-ASCII text, such as why a devstack debug failed or a large copy did not arrive; it ignored them.
- `watch` no longer misses a notice posted while it connects, looks for news or another one is posted.
- `take -show` is recorded in the audit log, as `take` is.
- `send` on the hub leaves no packed folders in the temporary folder when an item fails.
- `setup edge`, `setup move` and `setup key` refuse a key path the configuration would refuse, before changing anything; they left the machine without a hub.
- Against a hub older than 2.0, `watch` waits 10 minutes before asking again for an operations session, not 1 second.
- A job stopped with `job stop` on a Linux or macOS hub shows exit code 137, as on Windows, not -1.
- `setup move` says where the new hub has a JDK 8 when `JDK_8` is not set there.
- `setup edge` and `setup move` accept an IPv6 address for the hub, as `config set hub.host` does, and copying files from such a hub works.
- `devstack debug` and similar commands ask for `--project` and `--service` when their input is the null device, instead of ending with `EOF`.
- `check` on the hub refuses `-active` and `-out`, which it ignored.
- `check` recognizes the same VPN products when `ipconfig` cannot be read.
- Requests to the hub no longer carry an `id`, which the hub never read.
- `setup hub -edge-ip` accepts IPv6 addresses and ranges, so an edge can pair with a hub it reaches over IPv6; the command it prints for the edge has the hub's IPv6 address.
- An error loading the configuration says what to do and exits with code 10, like the other configuration errors.
- `check` compares this machine's gitsi with the one the hub publishes for its system, as `update` does, not with the hub's own build.

## [4.0.0] - 2026-12-20

The hub on the network: an edge away from home reaches its hub through a tunnel the user hosts, and short commands share the
session of `gitsi watch`. Hubs and edges of 3.11 keep working with this version: an edge on 4.0 reaches a 3.11 hub through the
tunnel, and sharing the session of `watch` needs both on 4.0. A devstack manifest whose selection has the name of a component
is now refused (see below).

### Added
- `hub.tunnel_host` and `hub.tunnel_command`: an edge away from the hub's network reaches it through a tunnel the user hosts, used only when no address answers. The hub must present the host key already known for its address; `status` says when the tunnel was used, and git follows the same way.
- `setup edge -tunnel <host> -tunnel-command <command>` pairs away from the hub's network: the key read through the tunnel must match `-hostkey`. Pairing again on the hub's network keeps its tunnel.
- `docs/TUNNEL.md`: hosting the tunnel on the hub, the edge's token, and what each failure means.
- `gitsi tunnel-proxy %h` carries ssh through a WebSocket tunnel such as Cloudflare's, so an edge needs no tunnel client of its own. `setup tunnel-token` saves the tunnel's service token from stdin in a file only the user can read.
- With `gitsi watch` running, its sessions leave the tunnel once the hub's network answers again, and no command waits for the LAN away from home.
- `check` goes on through the tunnel when the hub's address does not answer, and a failure through it says what to look at (the tunnel's command, its access, the hub and its tunnel). On the hub's network, `check` and `setup edge -tunnel` try the tunnel too, so a problem shows up while it can still be fixed there. `setup key` goes through the tunnel too.

### Changed
- **Breaking:** a devstack manifest whose selection has the name of a component is refused when it is read, with a message that
  says to rename the selection. `--service` took the selection, so that component could not be chosen alone.
- While `gitsi watch` runs, `send`, `take`, `take -list`, `status` and the hub's greeting go through a session `watch` keeps open
  instead of a new ssh each, as the quick hub operations already did. Through a tunnel this saves seconds per command. A hub
  without it (older than this version) keeps working as before.
- ssh checks the hub's key in the `known_hosts` of the home folder gitsi uses, the same file gitsi reads to recognize the hub.

## [3.11.1] - 2026-12-20

### Fixed
- `gitsi watch` waits for the check of its own executable to stop before it returns.

## [3.11.0] - 2026-12-19

Fixes from a repository audit. Hubs and edges of 3.10.x keep working with this version.

### Security
- A `provider` target of `devstack` is answered inside the edge gateway, without a listening port: a web page or another local program could ask it for a token or run the owner's command.
- `audit.log` on the edge records `provider add` and `rm` and every request a provider answers. A command of an agent session cut in the log keeps its length and hash.
- `policy set clip off` stops a running `watch` from sharing. Turning it on still needs a restart.

### Changed
- `clean` and retention now remove jobs lost for 14 days, `run -repo` working clones unused for 30 days, and what a cut off `send` left in the mailbox after 7 days.
- The edge gateway waits longer between reconnections: up to 30 seconds, or 2 minutes when the hub refuses it.
- `send` refuses a folder over the limit on the hub too, and `-name` with several paths. `setup move` refuses content over its limit before uploading it, and lists the links of a private folder it leaves behind.
- `gitsi status` asks the hub its questions at once.
- `setup key` on a Linux or macOS hub says it works with Windows hubs only.
- An edge writes `@` inside a user or machine name as `.`, and every command accepts the same identities.
- `devstack` puts its build proxy first in Maven's settings, warns about a proxy in the user's own, and rotates `processes.log` past 1 MiB.

### Fixed
- Two `run -repo` of one repo no longer run each other's snapshot.
- `~/.ssh/config`, `known_hosts` and the PowerShell profile are no longer cut or replaced when a marker is missing or the file cannot be read; a UTF-16 profile keeps its encoding; a hand-written `Host` block ends at the next `Host` or `Match`.
- `devstack debug` works whatever the git diff settings are, with a nested clone or an empty submodule folder, and removes its patch from the hub's inbox. A checked out submodule fails saying how to leave it out.
- Cancelling a `devstack` command stops everything its tools started. On Linux and macOS the hub gateway no longer stops with the terminal that started it.
- Every `provider` target of a selection is served, and a failing provider says why.
- `take -clip` resumes a partial download; a resumed upload takes the sender and recipients of whoever resumes it; sending an item again starts its retention again.
- In auto mode, a received text is sent again once something else was sent.
- `setup move` places files on another drive than the hub's home.
- `uninstall` no longer keeps an old `sshd_config` backup that a later one would restore.
- `check` diagnoses Linux and macOS hubs, and their edges are no longer all named `user@edge` in mirror reports.
- `watch` hashes a rewritten binary once; `mirror` says why a branch could not be confirmed.
- A `config.json` saved with a byte order mark is read, `policy set` takes `--yes`, and the private values file is left out of a bundle whatever its case in the manifest.
- The pull request link of `publish`, a detached HEAD, the order of features in `check` and the reason `svc up` cannot listen are shown right.
- The documentation matches the program: listeners, processes, files and Windows API calls in `SECURITY-REVIEW.md`, the layers in `ARCHITECTURE.md`, the check kinds in `DEVSTACK.md` and other outdated statements.

## [3.10.3] - 2026-12-19

### Changed
- Sizes are written in binary units everywhere (`KiB`, `MiB`), ages as `just now`, `never` or `N days ago`, commits with 10 characters, and `policy` shows each switch as `on` or `off`.
- A mirror's age on the hub is counted from when its report arrived, so an edge with a wrong clock does not make it look fresh or stale.
- Branch and path checks accept ordinary branch names and Windows paths with brackets and accented letters, and refuse what Git refuses.

### Fixed
- Folders sent between machines keep their executable bits, and private clipboard files are written readable only by their owner.
- `clean` handles a damaged mailbox item, and `take` keeps a text it could not show.
- The gateway's helper processes open no console window on Windows.
- `ssh` calls to the hub no longer print the post-quantum key exchange warning. An existing `~/.ssh/config` block gets the option when gitsi next writes it.
- Git is asked for English output, so a localized Git does not change what gitsi reads from it.
- The message for an invalid debug port says that 0 asks for any free port.

## [3.10.2] - 2026-12-17

### Changed
- The repository has a contributor license agreement (`CLA.md`: contributors keep their copyright and license it to the maintainer, accepted by ticking the box in the pull request template) and a trademark policy (`TRADEMARK.md`: what may be done with the name "gitsi"; a modified version needs its own name). No change to the binary.

## [3.10.1] - 2026-12-16

### Changed
- The repository has a code of conduct (Contributor Covenant 2.1), issue templates for bug reports and proposals, and a pull request template with the project's checks. Every change needs the maintainer's review, and workflows may only use GitHub's own actions and Tailscale's, pinned to a commit. No change to the binary.

## [3.10.0] - 2026-12-16

### Changed
- gitsi is now licensed under the GNU Affero General Public License v3.0. Versions up to 3.9.0 were released under the MIT license and remain so. `CONTRIBUTING.md` says under which terms contributions are accepted, and `SECURITY.md` which versions get fixes and how disclosure works.
- `devstack plan` and `up` name the files that changed inside a mounted folder (`mounts /etc/app (changed: compose.yml)`), so a container recreated by an edit to a file it does not read shows which mount to narrow; `docs/DEVSTACK.md` recommends mounting only what each container reads (#61).
- Only current releases stay published: install a specific version with `GITSI_VERSION` only for those listed on the releases page.
- CI: the release reuses main's CI run on the tagged commit instead of repeating it; the built binary is run on each system's own job instead of separate smoke jobs; the cross-compile job only builds (vet runs natively on each system); the Windows OpenSSH setup is one shared action; CodeQL cancels superseded pull-request runs. The compatibility tests build gitsi 1.9.0 by its commit.

## [3.9.0] - 2026-12-16

### Added
- `devstack plan` says what an `up` would do to what runs now: which images it would build, which containers it would recreate or start and which jobs it would run, each with its reason (the names of the variables or mounts that changed, never a value). `-all` shows the whole selection, as before; with `--json` the comparison is in `changes`.
- `gitsi devstack connect` keeps the edge's destinations open on their own for what runs, so `up` ends when it is done and closing its terminal does not cut them.
- `gitsi run` hands what is piped into it to the remote command, as ssh does: `Get-Content s.ps1 | gitsi run 'gitsi agent run -shell powershell -'` (#33). In a loop that reads its own input, give `gitsi run` an empty one.
- `gitsi --json status` has each row's values in `data`: the hub's address and version, how many items and jobs, the repo's branch and what is left to send or receive (#38).
- `gitsi --json` works with `version`, `policy` and `update -check`, and `gitsi update -check` names both versions (#36, #39).
- Shared mailbox between several edges (opt-in, decided by the hub): with `gitsi config set mailbox.shared on`, what any machine sends reaches every other one, each machine takes it for itself, and `take -list` says who sent it. `send -to hub|user@machine` narrows it; `watch.report`, `run -repo -get` and `job get` address only who needs it. It becomes the default in the next major version (#59, #48).

### Fixed
- `gitsi repo get` of a repository that only has origin mirrors checks out the mirror of its default branch, or the only one, instead of leaving an empty folder, and later fetches bring the mirrors (#30).
- `gitsi mirror add`, `sync` and `rm` wait for a cycle of `watch` that is running, as `devstack up` does, instead of failing after 30 seconds (#31). `mirror add` says how to bring only the new repositories: `gitsi mirror sync <name>...` (#32).
- The main help lists the `gateway` and `provider` groups (#35), and the README's table has every command (#40).
- `gitsi --json provider ls` prints a list, with the built-in provider, instead of `null` (#37).
- A command of the other role says how to run it from this machine (#41), and a devstack project given without `--project` gets the right command (#34).
- `devstack up` no longer fails with "mirror branch changed during selection" when `watch` brings a commit to the mirror while the deployment keeps the previous one.
- `devstack up` after `devstack follow` keeps the commit that was followed.
- `agent run` returns once the processes its command left behind are gone on Windows. 3.8.0 waited for a count that Windows lowers before they end, so they could still finish a write.
- `gitsi run -cwd` and `gitsi job start -cwd` take a folder of a Windows hub written with `\`, as Explorer copies it; on another hub the error says to use `/` (#50).
- `agent run` no longer waits for a Git Credential Manager window on the edge when a credential expired: git fails at once with its own message (#55).
- `gitsi setup edge -hostkey` checks the hub's key before it writes anything: a key that does not match no longer leaves `~/.ssh/config` pointing the alias to that machine (#42).
- `gitsi setup edge -hostkey` with a hub that does not answer reports it as unreachable (exit 11), with what ssh-keyscan said and what to check, instead of "ssh-keyscan: exit status 1" (#43).
- `gitsi sync` on an edge never falls back to `origin`, the target repo: in a repo not shared with the hub it says to run `gitsi share` instead of pushing the branch to GitHub. `-remote origin` still does it on purpose, and an `origin` that is the bridge is used as before (#45).
- A mailbox item keeps the number `take -list` shows while it lives, and the number is not given again: `take 2` or `take -rm 2` can no longer reach another item when something was taken, discarded or sent in between (#47).
- `gitsi setup hub` on a hub that works no longer stops sshd: admitting one more edge leaves the other edges' sessions (`watch`, tunnels, agent sessions) open, and sshd is restarted at the end only when its configuration changed. A step that fails puts the previous `sshd_config` back, and `sshd_config` and the authorized keys are written whole (#44).
- `gitsi share` refuses a bridge repo with the same name that belongs to another project (no history in common) before setting the remote or pushing, and says to use `-name` (#46).
- `devstack doctor` and `config template` ask for a free loopback address on the edge (e.g. `127.0.0.1:18090`) for a destination served by a provider, instead of a host reachable over the VPN (#57).
- `gitsi gateway status` where the gateway is not running says so (`"running": false`), with the policy and how to start it, and exits 0; `gateway logs` reads the connection history without the process; `gateway connection` and `gateway target` alone list (#54).
- `gitsi watch` in a terminal no longer leaves one waiting process per update: the first one starts each new version in turn, so there are never more than two (#52).
- A copy a password manager marked as private, sent with the shared clipboard's hotkey, arrives marked as private too: the other machine keeps it out of its clipboard history, cloud sync and monitors (#53).
- `gitsi svc ls` asks the hub which services answer with a hub operation, so it works on a hub of any OS, and shows `in use (not gitsi)` when something of the edge, not `svc up`, holds a service's local port (#51).

### Changed
- `gitsi --json` with a command that has no JSON form fails with code 2 instead of printing text (#36).
- **`devstack up` keeps the deployed commits** in hub mode. New ones come with `-update`, for every repository or only for the services named with `-only`; `-force` brings them too. Until now every `up` of a registered project brought them. `up` says which repositories have other commits in the hub's mirrors. It needs 3.9.0 on both machines; otherwise `up` works as before.
- Before deploying, the edge checks each destination once instead of twice, and all of them at the same time; `devstack plan` asks the origins for their branches at the same time too.
- `devstack up` deploys only what differs from what runs, as `devstack plan` shows it: the components that did not change are not sent to Compose again, and their health is not waited for. A new version of gitsi no longer causes a full rollout. `-force` rolls out everything.
- On a registered project, `devstack up` recreates a container only when something it uses changed. Every edit, even to a file nobody mounts, used to recreate all the services that mount a file of the project, and to run the initialization jobs again. The first `up` with this version recreates those services and runs the jobs once.
- On an edge that does not reach a destination, `devstack doctor` and `up` name the edge that serves it (or served it, and until when) instead of asking for its addresses there; the hub's gateway shows each edge by the machine it runs on (user@machine) (#58).

- `devstack status`, `doctor` and `routes` say which edge serves each remote destination and since when (`served by user@laptop since 10:31`), or until when one did, instead of "edge target available" (#56).
## [3.8.0] - 2026-12-16

### Added
- Pairing takes one command on each machine: `gitsi setup edge` prints the exact line for the hub, waits, and finishes on its own when the hub admits it.
- `gitsi setup hub ls` lists the edges a hub admits and `gitsi setup hub rm <name>` removes one. `setup hub` takes `-edge` (its name), several addresses in `-edge-ip`, and `-host`: on a machine that does not have that address it changes nothing.
- `gitsi setup move` copies what a hub holds to another hub and checks the copy: bridge repos, registered projects, their private values with the folders they name, the proxy's CAs and the agents' hosts. The current hub keeps working; `-dry-run` shows what would be copied and which tools the new hub lacks.
- `setup move -finish` hands over to the hub that was copied to: it closes this machine's SSH server, copies what is left with the waiting mailbox items, sets the hub's state aside without deleting anything and makes this machine an edge. A failure half-way puts everything back, and `setup move -undo` does it later.
- `hub.addresses`: an edge keeps every address of a hub that changes network and uses the one that answers with the same host key. `setup edge` adds them on its own when it finds the same hub elsewhere.
- gitsi installs with one line, without administrator rights: `install.ps1` (Windows) and `install.sh` (Linux and macOS) come with each release. They check the SHA256, put gitsi on the account's PATH on Windows, and update it when run again, also while it is open.
- `setup hub` warns when `gitsi` is not on the account's PATH, and `setup move -finish` says that the new hub also needs the shared clipboard turned on.
- `setup hub` and, on the hub, `gitsi check` warn about other firewall rules that open the SSH port to any machine.

### Changed
- `devstack up` from an edge asks the origin for each branch once, not twice. The first time went one repository after another and showed nothing: with dozens of them over a VPN it took minutes. When a mirror fails, the error now says why.
- `devstack up` starts compiling the next service while the jar of the previous one is being put in its image. What compiles at once is still `GITSI_DEVSTACK_PARALLEL`.
- `gitsi mirror sync`, and so the cycle of `watch`, synchronizes eight repositories at a time instead of one after another.
- Every line `devstack up` leaves on screen starts with the time of day, and without a console the phase in progress is written every 30 seconds.
- `setup hub` adds an edge to the ones the firewall already admits, instead of replacing them.
- `setup edge` asks before turning a hub into an edge (`-yes` skips the question) and refuses this machine's own address.

### Fixed
- Maven builds that run at once failed with `Could not open file channel ... after 5 attempts` and started over: gitsi asked Maven to wait longer for a lock with names Maven does not read.
- `gitsi policy set <feature> on` without a terminal (over SSH, in a script) waited forever for an answer. It now fails at once and says to add `-yes`; a `y` sent through a pipe no longer confirms it.
- On Windows, `setup edge`, `config set` and `uninstall` left `~/.ssh/config` with the folder's permissions, and `ssh` refused it when they let in another account. A key refused for that reason is no longer reported as not registered on the hub.
- On Windows, a command that started right while another gitsi saved the configuration could run as if this machine had not been set up.
- `devstack up` stopped everything at its last step when a remote destination behind the edge declared a check with an exchange (`postgres`, `sftp`, `smtp`, or its own `send`/`expect`): the edge closed the connection before the question reached it.
- `devstack up` failed when the cycle of `watch` was synchronizing the mirrors for more than 30 seconds. It now says who it waits for and goes on when the cycle ends.
- On Windows, with the machine under load, a process started by an `agent run` command could outlive it, also after its timeout, and a command that ended at once could be reported as not started (`Access is denied`).
- Tunnels (`svc up`, `devstack debug` from an edge) answered slowly with OpenSSH 9.5 and later, which delays small packets to hide typing rhythm. Over Wi-Fi, a query on an open connection went from 63 ms to 5 ms.

## [3.7.0] - 2026-12-15

### Added
- `gitsi agent install claude` (edge, feature `egress`): brings the Claude Code the hub has installed, checks its SHA256 and that it runs, and puts it in `~/.local/bin` and in the account's PATH. Nothing has to be published on the hub. `gitsi agent chat -- claude` finds it at once, also in a terminal that was already open, and says how to install it when it is missing. Both machines need this version.

## [3.6.0] - 2026-12-15

### Added
- **Agent sessions**: `gitsi agent open` on the edge (feature `agentexec`, off by default) lets the hub run commands there while that terminal stays open, and `gitsi agent run` and `gitsi agent ls` on the hub use it. Live output, the command's exit code, `-shell`, `-cwd`, `-timeout` and `--json`; on the edge, every command in sight and in `audit.log`, `-ask` to approve each one, and it closes after an hour without use. See `docs/AGENT.md`, with what to know before opening one. Both machines need this version.
- **An agent on the edge that goes out through the hub**: `gitsi agent chat -- claude` (feature `egress`, off by default) runs an agent on the edge whose connections to the hosts the hub lists go through the hub; every other one goes out from the edge. `gitsi agent host add|ls|rm` keeps that list on the hub, with `claude` and `codex` ready to add. See `docs/AGENT.md`.

### Changed
- The philosophy says precisely when the hub may run something on the edge: only inside an agent session its owner opens by hand (decision D43).
- An edge on Linux or macOS identifies itself with its host and user names instead of `user@edge`.

## [3.5.4] - 2026-12-15

### Fixed
- Builds in parallel could fail with `Could not open file channel for '...\.m2\repository\.locks\...'`: Maven processes lost the race for a lock file of the shared repository. The lock now waits longer and keeps its files, and a build that lost it runs Maven again (up to twice).

## [3.5.3] - 2026-12-15

### Added
- `build.maven.skip_test_compile: true` builds a Maven recipe with `-Dmaven.test.skip=true`, so the test sources are not even compiled (the default stays `-DskipTests`). It is part of the build's identity: turning it on rebuilds that image once.

## [3.5.2] - 2026-12-15

### Fixed
- The Build row counted `0/N built` for the whole build: the images that start and finish were not being counted.

## [3.5.1] - 2026-12-15

### Added
- When an image is rebuilt, the reason names what changed (`build inputs changed: inputs, tool PATH`): the recipe, the image, the revision, the build inputs, the working tree or a tool setting. Values are never shown, only names.
- When `devstack up` redeploys instead of just checking that the applied selection runs, it says what changed since the last up (manifest, plan, values, edge values, a build's inputs...) or which check failed (a service, the listeners, the gateway).
- The Build and Services rows show the progress (`5/40 built, waiting orders-api 74s +1`) instead of the last message, and Infra names what it is starting and what took 3 s or more.

### Changed
- Images are built at most half as many at a time as the machine has cores, between 2 and 4 (it was 2); `GITSI_DEVSTACK_PARALLEL` still sets it.

## [3.5.0] - 2026-12-14

### Added
- `devstack up --keep-on-failure` leaves what a failed up already started, without rolling back. The next `up` continues it and creates again what is unhealthy; `devstack stop` still goes back to the previous deployment.
- A service that fails to become healthy reports the line that explains it (the manifest's `failure_patterns` first, then any error), the names of the variables each remote dependency injected, and the path of its whole log, saved before the rollback.
- `parallel: N` in the manifest starts services without waiting for the ones they require, at most N at a time; a component's `starts_after` names what it cannot start without.
- `devstack up` shows a row per service as it becomes ready, what is still pending, and where each dependency is (local or remote).
- `devstack doctor`, `plan` and `up` warn about service variables that point outside the stack: not a service, the gateway or what a declared destination injects.
- `devstack status` and `doctor` say when the edge gateway is not connected and which destinations cannot be reached.

### Changed
- Mirrors are verified eight at a time, shown as one row with a counter; only what was synchronized or failed gets a line.
- The `Process start` / `Process finish` lines of `devstack up` need `--verbose`; `processes.log` still records every process.
- A successful Maven check is remembered for a day.

### Fixed
- A destination whose edge check verified a TLS name the containers do not receive now blocks `up`, instead of passing the check and failing after the deployment.

## [3.4.2] - 2026-12-14

### Changed
- DevStack starts independent services together and waits for health once per Compose group and dependency wave, rather than serially per service. Resume skips services already running and healthy, then starts or checks only the remaining services.
- DevStack `up` reports the active check and elapsed time while it checks deployment state, prerequisites, destinations and repositories. It logs each Docker, Compose, Git and build-tool process with its duration, shows how many repositories are being verified at once, and reports the duration of each preflight phase.

## [3.4.0] - 2026-12-14

### Changed
- DevStack verifies origin and hub tips without transferring unchanged repositories. The output reports verified and synchronized counts.
- DevStack checks the recorded image ID and build inputs before reusing local images. It can reuse completed builds after a rollout rollback and explains why it rebuilds.
- DevStack validates selected Compose services together by group and reports elapsed resolution, build and apply times.

## [3.3.1] - 2026-12-14

### Fixed
- Release archive verification now checks checksum paths from the artifact directory and uses the correct checksum command on Linux and macOS.

## [3.3.0] - 2026-12-13

### Added
- Native desktop clipboard adapters across Windows, Linux and macOS, including macOS PNG images and Finder file lists.
- Release archives for Windows, Linux and macOS on amd64 and arm64, with native archive smoke checks before publishing.
- Git and Docker Compose availability diagnostics that identify whether the edge or hub needs the missing tool.

### Changed
- CI combines native platform and instrumented CLI coverage profiles and enforces an 85% project statement coverage target.

## [3.1.0] - 2026-12-12

### Added
- Gitsi lab tests all nine Windows, Linux and macOS edge and hub pairs over Tailscale using GitHub Actions workload identity federation.

### Changed
- Background jobs use a detached Go supervisor on all three platforms. Windows uses a Job Object to stop the process tree and can still read and stop legacy jobs after checking their process identity.
- Unix hubs publish a native executable and repository jobs use the hub's shell. Updates preserve executable permissions on Unix.

## [2.6.0] - 2026-12-11

### Added
- `devstack plan` shows, for each remote destination, the path of its connection: consumers -> proxy:port -> listener -> edge variable. The plan JSON gets `gateway` per component. `doctor`, `up` and `status` keep their output.
- The deployment that `up` and `status` print is grouped (Services, Infrastructure, Jobs, Destinations) with the revision each runs and why it is there, instead of repeating the whole plan with its `required:` lists. `plan` keeps the detailed form.
- `devstack up` shows its progress as Compose-style phase rows (Resolve, Build, Infra, Services), each with a final state and the time it took, instead of loose stage lines. An interactive console rewrites the active row with a live timer; a log writes one line per phase. A remote `up` renders the same rows from the hub's stage events.
- A dependency can describe each value the user must set (`dependencies.<name>.keys`); `doctor` prints that help next to each missing key, and the edge address variable gets an automatic line (a real host:port reachable over the VPN). `devstack config template --format env` writes a `.env` with each missing key's help as a comment.
- `doctor` warns when a service's `JAVA_TOOL_OPTIONS` points to a bind-mounted truststore whose file is not on the hub (a missing truststore makes the JVM fail to start).

### Changed
- One renderer for the devstack listings: aligned columns and a single "+N" truncation. `devstack config list` aligns its columns, and `plan`'s reason lists end with "+N" like the rest.

### Fixed
- `devstack up` no longer aborts when a previously deployed image was already pruned: the retain step (kept for rollback) skips an image that no longer exists instead of failing.

## [2.5.0] - 2026-12-10

### Added
- `x-devstack.always`: components that every selection includes (observability, for example), so no component repeats them.
- `environments.<name>.extends` and `local`: an environment starts from another one and lists the base's remote targets that
  are local here, so a hybrid profile (non-replicable dependencies remote, the rest local) does not repeat the whole `dev`
  profile. What it declares replaces or adds per key.
- `devstack plan` reports its problems like `doctor`: the values to set per machine, one line per key, instead of one long line per component; "required by" lists stop after three names and `values:` became `needs:` (only the required keys; `--json` keeps everything).
- The `oracle` check falls back to opening the TCP port when `tnsping` is not installed on the edge (the Oracle Net handshake is then not verified); a failing `tnsping` now says which TNS error it printed.

- A dependency can give one named component its own variables (`env_for`), mount `volumes` in its consumers, and use
  `{KEY:default}` placeholders, so the hand-written per-profile Compose overrides are not needed.

### Changed
- The values a dependency's bindings ask for are derived after `extends` is resolved, in a stable order, so an environment
  that makes the dependency local no longer asks for them.

## [2.4.0] - 2026-12-10

### Added
- `provider: <name>` on a devstack target: the edge serves it with a command its owner defined on the edge (`gitsi provider
  add|ls|rm`, `gateway` feature), answering every GET with the command's output. `azd-token` is built in and `serve: azure-token`
  still works. The manifest names the provider; the hub never sends a command.

- `x-devstack.dependencies`: a dependency declared once for every profile (route, check, the variables its consumers get, and
  where each profile gets it from). The hub port of a target is derived from its name and the placeholders in `env` become
  required values. gitsi generates the Compose override for the consumers (`gitsi devstack config generated`). See
  docs/DEVSTACK.md. A manifest that uses it is not readable by gitsi 2.3.0 or older.

- A devstack check can be declared as data (`tls`, `send`, `expect`) instead of a kind, so a new protocol needs no code; the
  existing kinds keep working as shortcuts.

### Changed
- `devstack doctor` takes the variable to set from the error itself instead of reading it out of the message text; the text is
  only used for errors that are not gitsi's own (Compose).
- A devstack target no longer needs `protocol`: it defaults to the check kind, or TCP.

## [2.3.0] - 2026-12-10

### Fixed
- `gitsi devstack up` resumed the old containers after an edit to an environment override file or a values file, because only
  the Compose files themselves were part of the deployment fingerprint. Their contents now are; the first `up` after updating
  recreates the selection once.

### Added
- A devstack target with `serve: azure-token` makes the edge serve Azure access tokens from `azd auth token` through the
  gateway while `up` runs, so a service with a passwordless PostgreSQL connection (Spring Cloud Azure) gets a fresh token whenever it needs one,
  with no password to store and no `up` to repeat when it expires.
- `up` on a terminal offers to fix what blocks it right there: a `.env`/JSON file with the values, or one by one. `--values-file`
  does it without questions; values are stored once and the next `up` needs nothing.
- `gitsi devstack doctor --fix` and `up --fix` ask for each missing or invalid value, store it where it belongs and check again.
  `up` on an edge now also checks that every destination is reachable before it starts anything, and reports all problems at once.
- `gitsi devstack config set KEY` reads a value from a hidden prompt and stores it on the right machine.
- `gitsi devstack register` says "Unchanged" when the revision is already the registered one. `plan`, `up` and the other commands
  that use `--project` warn, without registering anything, when the hub folder the revision came from has changed since
  (`devstack.registered` answers `Source`; an older hub just does not).
- `gitsi devstack doctor` reports, read-only and all at once and in a short form (one line per value to set, with the components
  that need it, and the command once), what would stop `up` (values on each side, Docker and tools,
  unreachable destinations) and warns about bind-mount sources that do not exist on the hub, destinations without consumers and
  a stale registration, each with the command that fixes it. On an edge, `up` prints the same report when the values it needs
  are missing instead of stopping at the first error (new hub operation `devstack.doctor`; an older hub only skips its part).
- `gitsi devstack routes` shows, live after `up`, what each consumer of a remote destination resolves for the gateway's names and
  whether the edge listener is available (new hub operation `devstack.routes`).
- `gitsi devstack stop` ends by listing what keeps running and why, and how to stop everything.

### Changed
- A target's `consumers` is optional: left out, `plan` and `routes` use the components of the selection that require it, and
  the "no consumers" warning is gone.
- A mirror command that finds the mirror lock taken waits up to 30 s for it, and when it gives up names the holder
  ("gitsi watch (pid N)") instead of failing at once.
- `gitsi watch` restarts itself, in the terminal or the tray, when its executable is replaced on disk (a manual `gitsi update`,
  or `update -publish` on the hub), instead of going on with the old version; it checks every 30 s and needs no setting.
- A destination check that fails says what kind of failure it was (connection refused or timed out, the name does not
  resolve, the certificate does not match the TLS name, the server closed the connection or answered HTTP 502...), never the
  address or anything the peer sent.
- On an edge, `gitsi devstack config set` and `config import` (with `--project`) also store the hub's keys, sending them to the
  hub over the edge's session (new hub operation `devstack.setvalues`, `exec`, audited by key name): the whole configuration
  is done from one machine. The hub still refuses keys only the edge reads.
- `gitsi devstack config import` on the hub stores a key only on the machine that reads it and refuses a file with a key that belongs to
  the other one, naming where to import it. `config list` shows the side of every key and, on an edge, the hub's keys too
  (new hub operation `devstack.config`, states only). An edge 2.3 against an older hub still lists its own keys.

## [2.2.0] - unreleased

### Added
- A devstack manifest can be split: every `devstack.d/**/*.yml` next to `devstack.yml` is merged after it by Docker Compose
  (maps merge, lists append in path order, a later fragment wins a scalar). The registered archive and its digest include
  the fragments.
- `x-devstack.destinations` declares a remote dependency once (virtual component, gateway route and per-environment target)
  and is expanded when the manifest is read. Declaring the same name by hand as well is an error.

### Upgrade
- An edge older than 2.2.0 cannot read a registered project that uses fragments: run `gitsi update` on it. A manifest without
  `devstack.d/` and `destinations` behaves exactly as before.

## [2.1.2] - unreleased

### Added
- A devstack target can use `check.kind: tcp`: the connection opening is the whole check, for protocols that stay silent
  until a valid client speaks (IBM MQ).
- `gitsi devstack up` on a selection that is already applied and unchanged (same manifest, Compose files, commits, values and
  Gitsi build) no longer validates, builds or recreates anything: it starts what is not running (for example after the hub
  restarts), points the listeners at the edge and answers. The hub keeps a fingerprint of what it deployed; a debug deployment,
  `stop` or any difference falls back to the full rollout.

### Fixed
- `gitsi devstack up` started and saved the services without the environment's private values since the stages of `Apply` were
  split (2.0.x): they were loaded into a copy of the engine that was discarded. A service whose Compose file falls back to a
  default (the gateway's TLS directory) was recreated with an empty folder and never became healthy ("container ds-gateway is
  unhealthy"). The values now reach the rollout.
- A devstack service that does not start or become healthy now reports why: the end of its container log (private values hidden)
  follows the error, and is kept in the project's state, read before the rollback replaces the container. Before, only
  "container is unhealthy" survived and the cause had to be caught by hand.
- `gitsi devstack debug`, `undo` and `follow` from an edge use the SSH-session Docker configuration like `up` does, so a build on
  a Windows hub no longer fails with "A specified logon session does not exist" when Docker asks its credential store.

## [2.1.1] - unreleased

### Changed
- `send` of a folder hashes the archive while it writes it (one pass fewer over the data) and skips gzip when most of the folder
  is already compressed (jars, zips, images, video).

### Added
- `scripts/measure-send.ps1` (on an edge) times `send` against scp for a big file and for a folder of many small files.

### Fixed
- A build through the build proxy keeps the Maven installation's own `conf/settings.xml` (mirrors, profiles): the proxy is added
  to it instead of replacing it.

## [2.1.0] - unreleased

### Added
- `gitsi devstack debug` runs from any paired edge, in the service's repository: the hub builds the edge's uncommitted source
  (sent as a patch relative to a commit the hub's mirror has) and replaces the service, and the edge opens a tunnel to its JVM
  debugger on `127.0.0.1` and writes the IntelliJ configuration. `undo` and `follow` also run from an edge. The hub operation is
  `devstack.develop`; an edge and a hub of this version must run the same build.
- `gitsi devstack proxy` (edge) keeps a build proxy open for the hub's builds, `gitsi devstack proxies` (hub) lists the open ones,
  and `debug`/`follow` take `--via <edge>` or `--no-proxy`.
- `watch.notify` (off by default): `watch -tray` shows tray notifications when a devstack debug finishes or fails and when a
  build proxy ends.
- A second operation on the same project stops at once with "another operation is deploying <project> (<who>, since <time>)".

### Changed
- `Engine.Apply` is split into validate, prepare and rollout stages (no change in behaviour).

## [2.0.0] - unreleased

### Added
- `gitsi -v config show` also lists each setting's effective value and whether it comes from the file or the default, and
  the `GITSI_` variables set (the value only of those that cannot be private).
- With `-v`, each ssh run also tells where its time went: connected, authenticated, command sent and first output, in ms
  since ssh started; a session with the hub reports it when it closes.
- With `-v`, each command has an operation ID that the edge sends to the hub; the hub reports each request it served under
  that ID (time and error), and the edge shows it. No log files.
- `gitsi gateway connection list` shows how each connection's data flows through the SSH session (bytes, credit, unread
  bytes, last data) and, when a transfer stopped, which side stopped reading.
- `scripts/measure-ssh.ps1` measures on a real edge where short commands spend their time (median and 95th percentile of each
  milestone), with read-only commands only.
- `gitsi check` shows the public fingerprint of the key this edge presents, to compare with the hub's authorized_keys; with
  `-v` it also shows the options OpenSSH really applies to the hub (`ssh -G`), such as a proxy or another identity that
  `~/.ssh/config` adds.
- While `watch` runs, quick hub operations (`repo list`, `job ls`, the Docker container list, `devstack status` and the list of
  registered projects) travel through a session that `watch` keeps open instead of starting an ssh each (decision D35). Without
  `watch`, or when the hub's gitsi lacks it, they go through ssh as before; `-v` says which way a call went.

### Changed (breaking)
- The edge asks the hub's own gitsi for its operations (`gitsi __hub`, JSON in and out; `docs/HUB-OPS.md`) instead of
  sending PowerShell. An edge on 2.0 needs a hub on 2.0: against an older hub it stops before running anything, names the
  hub's version and says to publish the same gitsi on both machines. The hub's greeting now also announces its system and
  processor; `setup edge` saves the system (`hub.os`) and the edge starts its commands in that system's shell (PowerShell on
  Windows, sh elsewhere). Configurations from 1.x have no `hub.os` and keep working as Windows.
  Moved so far: `repo list`, `share` and `mirror add` (the bridge repo), `run -repo`, `run -get` and `job get`, the jobs (`job start`, `ls`, `logs`, `stop`, `get`, the jobs line of `status`), the Docker
  client's hashes (`docker`, `devstack`), `svc up -docker`'s container list (the hub runs `docker ps` itself) and every
  devstack call (`plan`, `up`, `status`, `stop`, registered projects); the hidden `__devstack_hub` command is gone.
- `update -publish` also keeps the hub's gitsi in `<home>/bin/<os>-<arch>/`, plus any other system's gitsi given as a file
  (`update -publish <file>...`, placed by its header); `update` on an edge downloads the one for its system. `<home>/gitsi.exe`
  stays, so 1.x edges still update from a 2.0 hub.
- `job start` repeated after its answer was lost finds the job it already started instead of starting a second one.
- `share` repeated after a cut reuses the hub's repo and says which branches it already holds; when `share` fails after the
  hub created the repo, the error says what was left on each machine and that the same `share` goes on from there.
- `devstack up` whose connection to the hub breaks asks the hub for its state and shows it, instead of reporting an outcome
  it cannot know; it never applies again on its own.

### Internal
- The tray menu reads the mailbox list in its own process (`internal/mailview`, shared with `take`) instead of running
  `gitsi take -list` as a child; the other lists still run gitsi as a child (D27).
- The devstack graph is built from already loaded Compose models, the gateway's connection history lives apart from its
  runtime, and new tests cover the build proxy's cleanup after cancelled concurrent downloads and that the JVM debug port
  belongs to the deployed service.

### Fixed
- When the hub could not create the bridge repo, `share` and `mirror add` now say so instead of reporting it created.
- A failed `devstack` build command no longer shows what an earlier command of the same build wrote to the shared log: its
  cause is read from where that command began writing.
- The hub refuses devstack requests when it is not a hub (the old `__devstack_hub` did not check its role).
- Two gitsi commands that change the configuration at the same time (for example `svc add` while `mirror sync` or the tray
  saves a setting) no longer lose one of the changes.
- A second `gitsi update` while another one runs stops at once and says so: the two could delete each other's download or
  cross their renames and leave no executable in place.
- When `gitsi update` cannot put the new executable in place nor bring the previous one back, it no longer says the previous
  one was restored: it says where it is and how to use it again.
- `gitsi update` refuses a download this machine cannot run (another system or processor) and keeps the current executable;
  amd64 builds are still accepted on arm64 Windows and macOS, which run them through emulation.
- `gitsi update` refuses an answer from the hub that is not a SHA256 in hexadecimal, instead of reporting a different version.

## [1.9.0] - 2026-12-08

### Added
- `devstack up` from the edge can give the hub's builds the package repositories that only the edge reaches: gateway targets
  with the consumer `build` are served through an HTTP proxy on the hub's loopback that lasts as long as the command.
- A `build.maven` recipe trusts certificates the hub's administrator places by hand in the gateway's `proxy-ca` folder, for
  company network gear on the way to an offered repository.

## [1.8.0] - 2026-12-08

### Added
- `devstack up` from the edge synchronizes four repositories at a time, and the hub builds two images at a time
  (`GITSI_DEVSTACK_PARALLEL`). It shows how long each repository, build and stage took.
- `devstack plan` runs the build tool and checks the JDK of each Maven recipe before anything is built.

### Fixed
- `devstack up` from the edge no longer reports the failure of an earlier attempt after succeeding.
- `devstack up` from the edge no longer fails with "A specified logon session does not exist" when Docker pulls an image.
- `devstack plan` says why a build tool is not found or does not run in the hub's SSH session, naming the links that hide it.

## [1.7.0] - 2026-12-07

Update the hub and the edges together: the gateway protocol is `gateway-tcp-v2`.

### Added
- Native TCP gateway (`docs/GATEWAY.md`): CLI-managed listeners, local and edge profiles, revision pinning and connection logs,
  with every connection of an edge carried over its single SSH session.
- `gitsi devstack` (`docs/DEVSTACK.md`): versioned Compose selections, local or on the paired hub, with pinned build inputs,
  native Maven and Docker recipes, Docker network setup and private gateway routing. Remote destinations are checked from the
  edge with built-in protocol checks.
- Devstack project registration, private configuration import, editable checkout from the mirror, JVM debugging with IntelliJ
  attachment, exact service rollback, mirror follow and `devstack test` (a service's Maven tests, without deploying).
- `gitsi uninstall`: lists what it will remove from this machine and asks first (`-dry-run`, `-yes`).

### Changed
- The hub keeps everything in one folder: its default home is now `~/.gitsi` (it was `~/gitsi`). A hub set up before moves
  the content of `~/gitsi` there, or keeps it with `gitsi config set home`.

### Fixed
- `gitsi update` no longer fails with "access denied" when a gitsi started before an earlier update is still running.

## [1.5.0] - 2026-11-27

### Added
- `gitsi mirror` (`docs/MIRROR.md`): the edge keeps origin branches the hub must follow mirrored on the bridge, in hidden refs
  (`refs/gitsi/mirror/<branch>`) that never collide with the shared branches. `mirror add` (or `add -list`, which shows the list
  and asks) creates the bridge repo when needed and seeds the edge's copy from the bridge, so only what the bridge lacks comes from
  the origin; `mirror sync` pushes only the branches whose tip moved, with an explicit lease; `mirror ls` and `mirror rm`. Toward
  the origin git never asks anything and may only use https and ssh; a failing repo does not stop the others.
- `watch.mirror on` (also in the tray's Settings): `watch` runs a mirror cycle when it starts and every 10 minutes.
- On the hub, `gitsi mirror ls` (and `--json`) shows what each edge mirrors, its last cycle and errors, STALE after 30 minutes
  without a cycle; working clones see the mirrors as `mirror/<branch>` after a `git fetch` (`repo get` and `repo sync` add the
  refspec).
- Retention: an edge's mirror report on the hub goes after 14 days without a cycle; `gitsi clean` on the edge removes the local
  copy of a mirror no longer followed.

## [1.4.1] - 2026-11-25

### Fixed
- With `clip.auto`, a screenshot (Win+Shift+S, the Snipping Tool) reached the other machine twice: the tool writes the clipboard
  again about a second later with the same image. Auto mode no longer sends again the content it sent less than 5 s before.

## [1.4.0] - 2026-11-25

### Added
- The tray menu of `watch -tray` covers daily use without commands (`docs/TRAY.md`): the mailbox (take to the clipboard or to
  `Downloads\gitsi`, view a text, discard after confirming, send what you copied), the repos' working folders (state, sync,
  publish, get a repo from the hub into a folder you pick, open the folder or a terminal), the hub's services (open and close
  tunnels, closed with the menu), jobs (output, stop), the edges and publishing a version (hub), `gitsi check`, the settings and
  the optional features, which are turned on after explaining them and asking. Lists are read in the background, so the menu
  opens at once.
- `repo share`, `repo get` and `repo sync` record the working folder in `~/.gitsi/workdirs.json` for the tray.
- `gitsi --json repo list`.

### Changed
- The tray icon and the executable's icon are gitsi's own mark instead of the generic application icon; the tray's has a dot for
  the state (connected, retrying, hub). The tray menu's entries are drawn as in the design (a two-line title, glyphs, a grey
  right-hand column, the mailbox's count as a badge) in Windows' dark or light theme.
- "Send every copy" moved to the tray menu's Settings; "Send the clipboard now" is now "Send what I copied".

## [1.3.1] - 2026-11-25

### Fixed
- The shared clipboard did not work for an edge whose `watch` connected before `clip` was enabled on the hub: the hub decided it
  once per session. The hub now reads its clip policy live, so turning it on or off applies to the sessions already open.
- A `watch` run with another profile (for example the end-to-end tests) was refused while the user's own `watch` ran: the
  single-instance lock is now per profile.

## [1.3.0] - 2026-11-25

### Added
- Shared clipboard between hub and edge (`docs/CLIP.md`): with the new `clip` policy on both machines and `gitsi watch` running on
  both, Ctrl+Shift+Alt+C sends what is copied and the other machine pastes it with Ctrl+V. Text, images and files copied in
  Explorer travel inside the watch session to a single slot on the hub that expires after 10 minutes. `clip.auto` sends every
  copy (skipping copies marked private by password managers); `clip.hotkey` and `clip.max_size_mb` tune it.
- `gitsi watch -tray` keeps watch in the tray, with a menu (send now, send every copy, log, quit) and notifications; its output goes
  to `%LOCALAPPDATA%\gitsi\watch.log`. Only one watch runs per user and machine.
- `gitsi watch` on the hub, to share its clipboard, and `gitsi watch -autostart on|off` (hub only) to start it on logon.

### Changed
- The edge's principle "nothing in the background" is now "nothing hidden or unattended": long-running things are started by hand
  and stay visible, in a terminal or in the tray; nothing starts on its own.
- The watch session carries frames both ways (clipboard items from the edge); protocol frames `KindClip` and `KindClipData` and
  the `clip` capability are new.

### Fixed
- Helper processes (PowerShell, git, ssh) no longer flash console windows when gitsi, or its tests, run from a process without a
  console, and background jobs started through WMI start hidden.

## [1.2.0] - 2026-11-23

### Added
- `gitsi publish` shows how many commits the branch and the PR have, whose they are and how much they change. It finds the branch the
  PR goes to; `-base` chooses another.
- `gitsi publish` warns when the PR will conflict with its base or the bridge has newer commits, and stops when there is nothing to
  publish (for example, a branch whose PR was merged).
- `gitsi sync` on the edge, when both sides have new commits, shows the hub's and asks whether to replace them; the replaced version
  stays recoverable on the bridge.
- `gitsi sync` carries an amended or rebased edge branch to the hub, and on the hub takes the edge's version when nothing of the
  hub's own is lost. It warns about uncommitted changes.

### Changed
- `gitsi publish` pushes the branch as one commit authored by the edge's Git user, replacing the branch on origin with
  `--force-with-lease`. The local branch and the bridge do not change. It stops when someone's commits on origin would be lost, and
  never rewrites shared branches.
- `gitsi repo status` compares a published branch with what was published.

### Fixed
- `gitsi publish` and `gitsi sync` with a detached HEAD (or during a rebase) stop instead of using `main`.
- `gitsi sync` no longer reports uncommitted changes that block it as diverging branches.

## [1.1.0] - 2026-11-21

### Added
- "Did you mean" for typos: a mistyped command or subcommand ("stauts", "repo lst") gets the closest names in one line instead
  of the whole help, and a mistyped option ("lst" for take) gets the closest options and the hint to run `gitsi take -h`
  instead of a usage dump.

### Fixed
- A mistyped option exits with code 2 (wrong usage), as documented, and its message is printed once.
- `gitsi job logs | stop | get` reject an argument that is neither a list number nor a job id at once, without connecting.
- A hub whose profile folder has accented letters (`C:\Users\José`) now works: its default layout uses the folder's 8.3 short
  name. When that is not possible (an apostrophe, or 8.3 names disabled), `gitsi doctor` on the hub reports it with the fix
  (`gitsi config set home ...`) and the edge's error says the same.
- `gitsi update` downloads from a hub path with spaces also with OpenSSH clients older than 9.0 (legacy scp protocol).
- An unreachable hub is reported as a network failure (exit code 11, with its action) in about 10 s, instead of "is gitsi
  published on the hub?" after 20 s.
- `gitsi help <command>` shows the command's help instead of running it with "help" as an argument. Help (`-h`, `--help`) no
  longer needs the feature enabled or a configured hub, never connects (`gitsi share -h` asked the hub first), and exits 0.
- Each option's default appears once in the help (`take -dir` printed it twice, the second time escaped).
- `gitsi repo get` on the hub uses the hub's layout as the default `-repos-dir` in every case.
- `gitsi take` reports a failure to finish writing a download (e.g. a full disk) as such, not as a hash mismatch.

### Security
- Names (user, host, alias, repo, remote) can no longer start with a dash, and ssh/scp get `--` before the target, so no value
  can be read as an ssh option.
- The hub values of a hand-edited `config.json` are checked again before connecting; an invalid one stops hub commands with
  the fix (`gitsi config set <key> <value>`) instead of reaching ssh.

## [1.0.0] - 2026-11-20

First public release.

### Added
- **Pairing and provisioning**: `gitsi setup hub` installs and hardens OpenSSH Server (key only, the given user only, local
  forwarding only), limits the firewall to the edge and validates with `sshd -t`, restoring the previous configuration on failure;
  `gitsi setup edge` creates the key, writes the `~/.ssh/config` block and pins the hub's fingerprint; `gitsi setup key` rotates
  the edge's key without cutting access.
- **Repo bridge**: `share`, `repo get`, `sync` (fast-forward only), `publish` (to origin, never to the bridge), `repo list` and
  `repo status`.
- **Mailbox**: `send` and `take` on both machines for files, folders, text and clipboard content, with end-to-end SHA256,
  resumable transfers, numbered lists and clipboard integration.
- **Services**: `svc` opens `-L` tunnels in the foreground, including one per port published by the hub's containers
  (`svc up -docker`).
- **Remote execution**: `run` with live output and the remote exit code, `run -repo` over the folder as it is, `-get` to bring
  results back, and background jobs (`job start | ls | logs | stop | get`) that survive the SSH session.
- **Hub notices**: `gitsi watch` on the edge and `gitsi edges` on the hub, with opt-in reactions (`auto_update`, `auto_take`,
  `report`, `auto_fetch`).
- **Docker**: `gitsi docker` sets up the official Docker client on the edge against the hub's engine over SSH.
- **Operations**: `status`, `check [--active]`, `update [-check | -publish]`, `policy`, `config`, `clean [-dry-run]`, tab
  completion for PowerShell, global `-v`, `-q` and `--json`, and stable exit codes per error category.
- Release archives for Windows amd64 and arm64 with SHA256 checksums.

[1.8.0]: https://github.com/ShizukaJiku/gitsi/releases/tag/v1.8.0
[1.7.0]: https://github.com/ShizukaJiku/gitsi/releases/tag/v1.7.0
[1.3.1]: https://github.com/ShizukaJiku/gitsi/releases/tag/v1.3.1
[1.3.0]: https://github.com/ShizukaJiku/gitsi/releases/tag/v1.3.0
[1.2.0]: https://github.com/ShizukaJiku/gitsi/releases/tag/v1.2.0
[1.1.0]: https://github.com/ShizukaJiku/gitsi/releases/tag/v1.1.0
[1.0.0]: https://github.com/ShizukaJiku/gitsi/releases/tag/v1.0.0
