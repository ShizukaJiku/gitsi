# Reaching the hub through a tunnel

An edge away from the hub's network reaches the hub through a tunnel that you host. The hub opens no port to the internet. The
edge uses the tunnel only while none of the hub's addresses answers, and only if the hub presents the host key the edge already
knows for its address (`DECISIONS.md` D48). This guide sets up both sides, with Cloudflare as the example. Any tunnel that
carries TCP to the hub's sshd works.

## 1. The hub's side

The tunnel must carry raw TCP to `localhost:22` and be yours: an anonymous "quick" tunnel (`cloudflared tunnel --url`) only
carries HTTP, and Cloudflare refuses ssh through it.

With Cloudflare, on the hub (a domain of yours in your Cloudflare account; `ssh.example.com` here):

```powershell
winget install Cloudflare.cloudflared
cloudflared tunnel login                                 # once: authorizes this machine for your domain
cloudflared tunnel create gitsi-hub
cloudflared tunnel route dns gitsi-hub ssh.example.com
```

Then `%USERPROFILE%\.cloudflared\config.yml`, with the id and the credentials file that `create` printed:

```yaml
tunnel: <tunnel id>
credentials-file: C:\Users\<you>\.cloudflared\<tunnel id>.json
ingress:
  - hostname: ssh.example.com
    service: ssh://localhost:22
  - service: http_status:404
```

Run it with `cloudflared tunnel run gitsi-hub`, and keep it running across restarts (a gitsi job, a scheduled task at logon, or
the service Cloudflare documents).

Put the hostname behind an access policy, or anyone could knock on the hub's sshd. sshd still only lets your keys in, but there
is no reason to expose it. In Cloudflare Zero Trust:
1. Access > Service credentials: create a **service token** for your edges. Copy the client id and the secret: the secret is
   shown once.
2. Access > Applications: add a self-hosted application for `ssh.example.com`, with a policy whose action is **Service Auth**
   and that includes that token.

Without the token the hostname turns everyone away: 403, or a redirect to a login page if the policy also lets people in by
email.

An edge prepared to become the hub (`gitsi setup hub -reserve`) needs a tunnel of its own, with another hostname, or the edges on
other networks could not follow it. Set it up on that machine in the same way, then run `gitsi setup hub -reserve -tunnel <host>`,
which checks that it leads there.

## 2. The edge's side

Pair on the hub's network first, as always (`gitsi setup edge`). Then give the edge the tunnel. gitsi carries a WebSocket tunnel
like Cloudflare's itself, so nothing else is installed (D49):

```powershell
gitsi setup tunnel-token        # the client id, then the secret, one per line
gitsi config set hub.tunnel_host ssh.example.com
gitsi config set hub.tunnel_command "gitsi tunnel-proxy %h"
gitsi check
```

`setup tunnel-token` keeps the token in `~/.gitsi/tunnel-token.json`, readable only by you. It reads it from stdin, so it never
lands in the shell's history. To pipe it from a file: `Get-Content token.txt | gitsi setup tunnel-token`.

Away from the hub's network, pair directly through the tunnel with the fingerprint `gitsi setup hub` showed. The key read
through the tunnel must match it:

```powershell
gitsi setup tunnel-token
gitsi setup edge -host 10.0.0.9 -user ana -tunnel ssh.example.com -tunnel-command "gitsi tunnel-proxy %h" -hostkey SHA256:...
```

**Another client.** `hub.tunnel_command` is any command OpenSSH can run as its `ProxyCommand` (`%h` is the tunnel's host).
- With `cloudflared access ssh --hostname %h`, the token goes in the user's environment (`TUNNEL_SERVICE_TOKEN_ID` and
  `TUNNEL_SERVICE_TOKEN_SECRET`).
- An interactive browser login does not work: ssh runs the command without a terminal, and `watch` runs it in the background.
- Quote a path with spaces: `"C:\Program Files (x86)\cloudflared\cloudflared.exe" access ssh --hostname %h`.
- Never put the token in `hub.tunnel_command`: `gitsi config` prints the configuration.

## 3. What to expect

- On the hub's network nothing changes, and `gitsi check` also tries the tunnel: a wrong command or an expired token shows up
  before you leave.
- Away from it, the first command finds the address silent (up to 1.5 s) and goes through the tunnel. The tunnel is then kept
  for 10 minutes. `gitsi status` and `gitsi check` say "through the tunnel".
- Another network may have a machine on the hub's address. A command that meets another key or no ssh there fails once, and the
  next ones take the tunnel. A command that fails through the tunnel makes the next one ask the hub's addresses again.
- Each new ssh through the tunnel costs about 2 to 3 s more than on the LAN. With `gitsi watch` running, short commands go
  through its session (about 1 s), it keeps the route fresh, and it moves back to the LAN once the hub's network answers.
- What stays open reconnects by itself on the new network: `watch`, `agent open`, `devstack connect`, `devstack proxy`, `gateway up`,
  `svc up`, the tunnel of `devstack debug` and `job logs -f`. ssh takes up to 90 s to notice a network that went away without
  closing the connection. They read the tunnel's configuration again each time, so setting it needs no restart. What was in
  progress is not resumed: a command of `run` or `agent run`, or a database connection inside a tunnel.
- git, docker and `ssh <alias>` follow the same route through the `~/.ssh/config` block, each call paying the tunnel's cost.

## 4. When it fails

`gitsi check` names the tunnel when it is the way that failed, with ssh's last lines, where the tunnel client explains itself.

| What `check` or the command shows | Likely cause | What to do |
|---|---|---|
| `the tunnel refused the connection (HTTP 403)` or `(HTTP 302)` | the token is missing, wrong or expired, or the policy leaves this machine out | `gitsi setup tunnel-token` with a valid token; check the policy |
| `(HTTP 530)` or `(HTTP 502)` with `is the hub on`, or cloudflared's `websocket: bad handshake` | the hub's tunnel is not running (the hub is off, asleep or offline) | start the hub, or `cloudflared tunnel run` there |
| `Connection closed by UNKNOWN port 65535` | the tunnel command ended before ssh spoke | run the command by hand to read its error; check `hub.tunnel_command` |
| `the hub's key for ... is not known on this machine` | the edge never pinned the hub's key | pair on its network, or `setup edge ... -tunnel ... -hostkey` |
| the hostname answers with another company's page or 403 | a corporate web gateway blocks the domain by its category | ask the network's administrators to allow it; do not work around it |

A network that blocks certificate revocation checks makes `curl` on Windows fail with `CRYPT_E_NO_REVOCATION_CHECK` on every
HTTPS site. gitsi and OpenSSH do not check revocation, so this does not affect the tunnel. Use `curl --ssl-no-revoke` only to
diagnose.
