# TCP gateway

The gateway is an optional native Gitsi capability, managed through `gitsi gateway`. Applications connect to a stable TCP listener on
the hub. Its two profiles select a TCP address reachable from the hub or a named target and revision offered by an edge.

```text
Client -> hub listener -> local TCP destination
                       \-> a stream in the edge-initiated SSH session
                           -> edge dials its approved TCP destination
```

The edge starts every SSH session and connects only to a target it configured with an authorized consumer. The hub receives the
target name, consumer and revisions. The target address, DNS and VPN configuration stay on the edge. Each side stores its own
configuration revisions and connection metadata. The gateway never opens an inbound socket on the edge beyond its loopback CLI
control. It forwards ordinary TCP bytes, including TLS, and supports half-close. It does not implement UDP, HTTP path matching,
header injection or a web administration interface. An HTTP-aware service or proxy can be one of its TCP destinations.

## Start and authorize

A devstack needs none of this: `gitsi devstack up` and `gitsi devstack connect` start its gateway and pair the edge by themselves.
For a gateway of your own, with the machines already paired (`gitsi setup hub`, `gitsi setup edge`):

1. On the hub: `gitsi policy set gateway on`, then `gitsi gateway up`, and leave it open.
2. On the edge, turn it on and have the hub trust the key it is already paired with (this works before step 1 too):

   ```powershell
   gitsi policy set gateway on
   Get-Content C:/path/to/edge-gitsi-key.pub | gitsi run 'gitsi gateway edge trust edge-dev -public-key-file -'
   ```

3. On the edge: `gitsi gateway up -id edge-dev`, and leave it open. `gitsi gateway status` in another terminal says whether the hub
   accepted it and, when it did not, why.

The edges reach **one** gateway of a hub, the one at `GITSI_GATEWAY_CONTROL` (default `127.0.0.1:9182`). A devstack whose gateway is
a container usually publishes it there: a second gateway on another port, with that variable changed on the hub, takes the edges
away from the first. When `gateway up` cannot start, it says what holds the port, and `gitsi gateway logs` keeps the reason.

The daemon challenges the edge to prove ownership of its configured Gitsi SSH key when it registers.
Both machines need OpenSSH `ssh-keygen` with `-Y` support. For an already deployed edge using a token, the legacy
`-token-file` remains available until both sides can be updated. Replacing the trust entry disconnects the old session.

Ctrl+C or `gitsi gateway down` stops the local process. The CLI asks the gateway to prove that it has the private `control.key` before sending it anything signed with it. The edge CLI listener
binds only to loopback. Every SSH session and remote-target connection is initiated by the edge.

`gitsi policy set gateway off` on the edge also closes the connections already open.

Each edge keeps one SSH session, which carries its control messages and up to 128 TCP connections at a time. Each
connection has its own flow control, so a slow one does not stall the others. A new connection costs no SSH login. They do
share the session: if it drops, they all close. Both machines must run the same gateway version.

A target with the consumer `build` is offered to devstack builds instead of to a listener: see
[Dependencies that only the edge reaches](DEVSTACK.md#dependencies-that-only-the-edge-reaches).

## Azure access tokens for a service

A service that signs in to Azure with a token (for example a PostgreSQL passwordless connection) cannot be given a password that
expires in an hour. A devstack target with `provider: azd-token` makes the edge, signed in with the Azure Developer CLI, serve
tokens for that target while the `up` session lives (nothing to start by hand; the target's check is that `azd auth token`
works). No port is opened for it on the edge: the `address_var` must be a loopback address and only names the target, and the edge
gateway answers the hub's connection itself, so no web page or other program on the edge can ask for a token. It speaks the
managed-identity protocol the Azure SDK uses when `IDENTITY_ENDPOINT` and `IDENTITY_HEADER` are set: it answers `GET ?resource=<https URL>` by running `azd auth token --scope <resource>/.default` and
returns the token with its expiry. Nothing is stored, and the SDK asks again when its token is about to expire. Offer that
address as a gateway target like any other (a devstack manifest does it with a destination); the service reaches it through the
hub's listener, so the token travels only inside the edge's SSH session. The only command it can run is `azd auth token`, for an
`https` resource name, and it only runs when the manifest declares the target and the edge has the `gateway` feature on.

### Other providers

`provider: <name>` with any other name asks the edge to serve that target with a command the edge owner defined on the edge
itself: `gitsi provider add <name> -- <command> [args...]` (also `provider ls` and `provider rm`; it needs the `gateway` feature).
`gitsi --json provider ls` returns an array with `name` and `builtin` for each provider, starting with `azd-token`. Configured providers follow in name order and include their `command` argument array.
Every `GET` that arrives from the hub for the target runs the command, without a shell, and answers with its standard output as the body (a
failing command answers 502). The manifest only names the provider: the hub never sends a command. If the edge lacks it, `up` and
`doctor` say which command adds it.

`audit.log` on the edge records `provider add` and `rm` (the program, not its arguments) and every request a provider answers (its
name, the resource asked and the status), never the answer.

## Configure and switch

On the edge, in a second terminal:

```powershell
gitsi gateway target add svc-vpn -address svc.internal.example:9000 -consumer client-app
gitsi gateway config diff
gitsi gateway config validate
gitsi gateway config apply
gitsi gateway target show svc-vpn
```

On the hub:

```powershell
gitsi gateway edge show edge-dev
gitsi gateway listener add svc -port 9000 -network loopback -consumer client-app
gitsi gateway profile set svc local -address svc-local:9000
gitsi gateway profile set svc edge -edge edge-dev -target svc-vpn -revision 1
gitsi gateway config diff
gitsi gateway config apply
gitsi gateway check svc -profile edge
gitsi gateway switch svc edge
gitsi gateway connection list
```

`connection list` shows, for each active connection that crosses the SSH session, how its data flows (`flow`): bytes sent and
received, the credit left to send, the bytes received and not yet read, when data last moved, and `stalled` when a transfer
stopped: "the other side stopped reading" (no credit left to send) or "this side's consumer stopped reading" (the window is
full). Run it on both machines to see which end stopped.

When an external component owns the local/DEV switch, use `listener add ... -edge-only` (or `listener set ... -edge-only`
to migrate a listener) and configure only the edge destination. The devstack uses Nginx `stream` for this switch.

Use the revision reported by the edge for the remote target. A listener has one authorized consumer and both profiles. The
initial selection is local. Switching to the edge verifies that the named consumer and revision are offered and that the edge
can connect to the destination. A switch affects new TCP connections. Established connections retain their selected destination.
A disconnected edge or failed dial closes new TCP connections to the selected remote route. Return explicitly to local with
`gitsi gateway switch svc local`.

Edits are staged until `gitsi gateway config apply`. Use `gitsi gateway config discard` to abandon them. Use
`gitsi gateway revision list`, `gitsi gateway revision show <revision>` and `gitsi gateway revision rollback <revision>` to
inspect history or stage a previous configuration; the last 50 revisions are kept, and the older ones a target is still offered
with. Applying a rollback creates a new configuration revision. Changing a target
address for the same consumer publishes a new target revision while keeping eligible historical revisions available for pinned
routes. Removing a target or changing its consumer withdraws that authorization for new connections. `gitsi gateway edge revoke <id>`
removes trust and disconnects the edge control session. Established data streams drain independently.

## Docker networks and the host name

The `loopback` listener is available for local testing. For Docker clients, set `GITSI_GATEWAY_NETWORKS` on the hub daemon to map
network names to dedicated interface addresses and allowed client subnets, for example:

```json
{"integration":{"bind":"10.231.117.10","source":"10.231.117.0/24"}}
```

Attach the gateway to that Docker network with the address above and alias `gitsi`. Configure listeners with
`-network integration`. The gateway binds that specific IP and checks the client's source subnet. Keep a private network for
one consumer. Its listeners can expose several ports. An orchestration system provides the network and DNS alias before starting
the gateway. Two services using the same port need separate bind addresses or different ports.

The optional [Docker example](../examples/gateway/compose.yaml) runs a Linux build of the same binary, a private client network,
Redis, PostgreSQL and Nginx. It publishes only daemon control on Windows loopback. The Gitsi SSH command on Windows connects to
that loopback endpoint to reach the container. For a different local control endpoint, set `GITSI_GATEWAY_CONTROL` in both the
hub's CLI environment and its Gitsi SSH process environment. Use `gitsi gateway up -listen <address>` to set the daemon's bind
address. The Docker example binds control inside the container so Docker can publish it to Windows loopback. Its local CLI can
run with `docker compose exec gateway gitsi gateway status`. A host CLI needs access to the container gateway's private
`control.key` via the same state directory.

When preparing a gateway image for the same rollout as the Windows binary, pass `GITSI_VERSION`, `GITSI_COMMIT` and
`GITSI_BUILD_DATE` as Docker build arguments. Both binaries then report the release version through `gitsi version`.

`GITSI_GATEWAY_DIR` overrides the default storage directory, `~/.gitsi/gateway`. It contains the control key, revision state
and rotating connection logs. Keep it private to the account administering that instance. Runtime staging is written atomically
and survives restart. Configure a control endpoint and separate directory for each independent local instance.

## Command reference

| Scope | Commands |
| --- | --- |
| Both | `up`, `down`, `status`, `check`, `config validate`, `config diff`, `config apply`, `config discard`, `revision list`, `revision show`, `revision rollback`, `connection list`, `logs` |
| Hub | `listener list/show/add/set/remove`, `profile set`, `switch`, `edge list/show/trust/revoke` |
| Edge | `target list/show/add/set/remove` |

Use `gitsi gateway` to see commands for the current role. `gitsi gateway logs -connection <id>` filters metadata by the same
connection ID on either side. The hub log identifies logical remote destinations. The edge log can show the privately configured
dial address. TCP payloads are not logged.

## Local verification

```powershell
go vet ./...
go test ./... -count=1
.\scripts\race.ps1
.\scripts\e2e-ssh.ps1
.\scripts\gateway-smoke.ps1
```

The gateway tests use Gitsi's negotiated frames through an in-memory SSH transport and exercise native sockets, half-close,
profile switching and revision pinning. The OpenSSH suite uses an isolated server on a free loopback port. The Docker smoke
test creates a disposable project with real PostgreSQL, Redis and HTTP services. Any other TCP service is
configured with the same listener and target commands.
