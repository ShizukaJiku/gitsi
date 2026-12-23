# gitsi philosophy

gitsi connects two machines with a **deliberate asymmetry**: one **serves** (the *hub*) and the other **initiates connections** (the
*edge*). Everything else follows from that idea.

## Principles

### 1. The edge initiates every connection
The edge **starts every connection** and **opens nothing to the outside**: no remote tunnels (`ssh -R`), no server, no listener
other than on `127.0.0.1` (local `-L` tunnels to consume the hub's services, and the endpoints its own programs use). What gitsi
does not want to do **cannot be asked for**: the transport interface has no reverse forwarding API and no way to listen outside
loopback.

The hub runs nothing on the edge unless the edge's owner opens an **agent session** (`gitsi agent open`): by hand, in a terminal, with its own feature
enabled. While that terminal stays open, the hub may ask for commands through it, and they run with the owner's rights; when it
closes, what was running stops and the hub has no way to ask again.

This is a **design** decision, not a limitation: even if the edge could accept incoming connections, gitsi would not use them.
Minimal surface, no port to open or inbound rule to maintain, and a simple mental model: *the edge asks, the hub answers*.

**The exception is asked for, by its owner and as an administrator.** An edge that is to replace the hub one day runs an SSH server from
the moment it is prepared (`gitsi setup hub -reserve`), because a hub that is lost cannot help to prepare it. It admits the hub and the
edges the hub admits, by key and address, and nobody else. It is as trusted as the hub from then on, and `-reserve -off` ends it.

### 2. The hub never initiates toward the edge
Every hub -> edge flow happens because the edge **pulls** it (the *mailbox* model): the hub leaves the item in its outbox and the
edge picks it up when it wants. The optional [TCP gateway](GATEWAY.md) uses the same pull model: the hub asks for a connection over the edge's outbound SSH session, and the edge dials an explicitly approved destination. The build proxy of a [devstack](DEVSTACK.md) `up` works the same way and lasts as long as that command. So does an agent session: the hub's requests travel inside a session the edge opened and keeps open. An agent that runs on the edge may go out the other way, through the hub, only toward the hosts the hub lists.

### 3. Each machine decides what is its own
The hub owns what belongs to it (where it keeps repos, mailbox, jobs and its binary) and **announces it**; the edge discovers it
and does not configure it. Nobody has to set or remember the other machine's paths, and moving a folder on the hub does not
require touching any edge.

### 4. Explicit opt-in, least privilege by default
Whatever moves content or runs something (mailbox, services, remote execution, shared clipboard, agent sessions) comes **disabled**. It is enabled with a conscious
act (`gitsi policy set <feature> on`, which explains what it enables) and leaves a local record (`~/.gitsi/audit.log`). Git,
diagnostics and configuration need nothing enabled.

### 5. Standard, transparent pieces
gitsi uses what the system already has (`ssh`, `git`, `scp`, `powershell`, the Windows API): no resident agents, no daemons on
the edge, no native dependencies. Users can see and reproduce by hand everything gitsi does.

**Nothing hidden or unattended on the edge.** Whatever runs for long is started by hand, stays visible (a terminal or a tray icon)
and quits from there: tunnels and `watch` close with Ctrl+C, or from the tray icon's menu. An agent session is always a terminal: it
shows each command the hub asks for and its output, and closes by itself when nobody uses it. Nothing starts on its own: no
services, scheduled tasks or logon entries. An edge prepared to replace the hub adds one: Windows' own SSH server.

### 6. Content-agnostic
gitsi neither inspects nor judges what is shared; that is the sharer's responsibility. It guarantees **integrity** (end-to-end
SHA256, resumable transfers, never overwriting without verifying) and keeps a **record**, nothing more.

### 7. Verifiable
The diagnosis (`gitsi check`) exists so users can confirm, in their own environment, that each piece works and that the edge
listens on nothing outside loopback. What gitsi claims, it can prove.

### 8. It composes, it does not pile up
Each capability is a module with a small contract (role, preconditions, policy). The command line is organized in flows (`repo`,
`svc`, `job`) plus a few daily commands, not as a flat list of loose commands.

## What gitsi is not
- Gateway access is limited to destinations explicitly offered by the edge, with separate permissions per destination. The hub cannot request arbitrary addresses or initiate an inbound connection there.
- The hub has no standing way to run anything on the edge: only an agent session its owner holds open lets it, and nothing reopens one but the owner.
- It is not a server on the edge, nor a synchronizer with listeners on both sides. A machine prepared to replace the hub is a future hub,
  not an edge that serves.
- It has no automatic failover: a person decides which machine is the hub.

Lifting these limits would be a change of philosophy, not one more option.

## Where it fits
Any pair of machines where one should limit itself to consuming: a workstation that may only make outbound connections and a
machine that can serve builds, containers and long jobs; a thin client and a build box.
