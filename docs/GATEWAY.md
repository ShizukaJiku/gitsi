# TCP gateway

The gateway is an optional native Gitsi capability, managed through `gitsi gateway`. Applications connect to a stable TCP listener on
the hub. Its two profiles select a TCP address reachable from the hub or a named target and revision offered by an edge.

```text
Client -> hub listener -> local TCP destination
                       \-> existing edge-initiated SSH control session
                           -> edge dials its approved TCP destination
                           -> edge opens a dedicated SSH data session
```

The edge starts every SSH session and connects only to a target it configured with an authorized consumer. The hub receives the
target name, consumer and revisions. The target address, DNS and VPN configuration stay on the edge. Each side stores its own
configuration revisions and connection metadata. The gateway never opens an inbound socket on the edge beyond its loopback CLI
control. It forwards ordinary TCP bytes, including TLS, and supports half-close. It does not implement UDP, HTTP path matching,
header injection or a web administration interface. An HTTP-aware service or proxy can be one of its TCP destinations.

## Start and authorize

Pair the machines with the existing `gitsi setup hub` and `gitsi setup edge` process. Run `gitsi gateway up` in a hub terminal.
The gateway control endpoint defaults to `127.0.0.1:9182`. In a second hub terminal, generate a new high-entropy token in a user-private
file. Deliver that file privately to the intended edge. Each edge needs its own token. The hub stores only its SHA-256 digest.

```powershell
# Hub, in a second terminal. Save this file in a private user directory.
$token = [System.Security.Cryptography.RandomNumberGenerator]::Create()
$bytes = New-Object byte[] 32
$token.GetBytes($bytes)
$token.Dispose()
[Convert]::ToBase64String($bytes) | Set-Content -Encoding ascii $env:USERPROFILE\gateway-edge-dev.token
gitsi gateway edge trust edge-dev -token-file $env:USERPROFILE\gateway-edge-dev.token
```

In the edge terminal, after receiving its token file:

```powershell
gitsi policy set gateway on
gitsi gateway up -id edge-dev -token-file $env:USERPROFILE\gateway-edge-dev.token
```

The edge uses the SSH identity and host already configured for Gitsi. It reconnects while the foreground command remains open.
Ctrl+C or `gitsi gateway down` in a second terminal stops the local process. The CLI authenticates locally with the gateway's
generated `control.key`. The SSH capability accepts edge registration and data attachment. CLI control operations stay separate.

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

Use the revision reported by the edge for the remote target. A listener has one authorized consumer and both profiles. The
initial selection is local. Switching to the edge verifies that the named consumer and revision are offered and that the edge
can connect to the destination. A switch affects new TCP connections. Established connections retain their selected destination.
A disconnected edge or failed dial closes new TCP connections to the selected remote route. Return explicitly to local with
`gitsi gateway switch svc local`.

Edits are staged until `gitsi gateway config apply`. Use `gitsi gateway config discard` to abandon them. Use
`gitsi gateway revision list`, `gitsi gateway revision show <revision>` and `gitsi gateway revision rollback <revision>` to
inspect history or stage a previous configuration. Applying a rollback creates a new configuration revision. Changing a target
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
