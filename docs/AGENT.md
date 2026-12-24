# Agents that use the other machine

Two independent features, both off by default. In both, the edge opens the SSH session.

- **An agent on the hub that uses the edge** (`agentexec`): an agent session lets a coding agent that works on the hub use what only
  the edge has: its repositories, its network, its logins. The edge's owner opens it by hand and, while that terminal stays open,
  the hub runs commands on the edge. The decision behind it is D43 in [`DECISIONS.md`](DECISIONS.md).
- **An agent on the edge that goes out through the hub** (`egress`): `gitsi agent chat`, [further down](#an-agent-on-the-edge-that-goes-out-through-the-hub)
  (D44).

## Open a session (edge)

```powershell
gitsi policy set agentexec on     # once: it explains what it enables and asks
cd C:\work                        # commands start in this folder
gitsi agent open                  # Ctrl+C closes it
```

The terminal shows every command the hub runs and its output, one number per command:

```
#3 > gh pr list --json title
#3 | [{"title":"Fix the login"}]
#3 = exit 0 in 1.2s
```

| Option | What it does |
|---|---|
| `-ask` | asks before each command: `y` yes, `n` no (also anything else), `a` yes to everything until the session closes |
| `-idle 1h` | closes the session after this long without a command; a command that is running counts as use; `0` never closes it |

The session also closes when the feature is turned off (`gitsi policy set agentexec off`). When the connection drops, what was
running is stopped and the session reconnects on its own, also when the hub is another machine now. When you pair
this machine by hand again (`setup edge`), or it becomes the hub, no other command starts and the session closes when what is running
ends: you decide whether to open one for that hub.

After `gitsi update` on the edge, the session starts again by itself with the new version, in the same terminal and folder and with the
same options, as soon as no command is running. A command asked for in that instant is refused, not cut, and the time of `-idle` starts again. With `-ask` it goes on with
the previous version and says so: close it and open it again.

## Use it (hub)

```powershell
gitsi agent ls                                    # which edges have a session open
gitsi agent run -- gh pr list --json title        # a program and its arguments, exactly as written
gitsi agent run -cwd app -- git log --oneline -5  # in a folder, relative to the one the session was opened in
gitsi agent run -shell powershell "Get-ChildItem | Where-Object Length -gt 1MB"
gitsi agent run -shell bash -                     # the script comes from the input: no quotes to escape
gitsi --json agent run -- git status              # one JSON object
```

- **Without `-shell` there is no shell**: no quotes, pipes or variables to worry about. With `-shell` (`powershell`, `cmd`, `bash`, `sh`)
  the script is one argument, or `-` to read it from the input. On Windows `bash` and `sh` are the ones of Git for Windows, never
  WSL's. `cmd` takes a single line.
- **Each command is a new process**: nothing is kept between them (folder, variables). Their input is empty, so a program that asks
  for data fails instead of waiting. git does not ask for credentials either, not even in Git Credential Manager's window: they
  must already be valid on the edge, and when one expires its owner signs in again there, in a terminal. When a command ends,
  whatever it left running ends too.
- **Output is live**, as UTF-8 text with LF line ends. It is text: bring a binary file with the mailbox.
- For something long, leave `gitsi agent run` in the background the way any other program is; up to 8 run at once. Stopping it stops
  the command on the edge.
- With several edges open, choose one: `-edge <machine>`, its alias or `user@machine` (`gitsi machines`).

### Files
Through the mailbox, which needs the edge's `send` (to bring) and `take` (to take) features:

```powershell
gitsi agent run -- gitsi send -to hub report.pdf  # prints the item's id; -to hub: not for the other edges
gitsi take -dir C:\tmp <id>

gitsi send patch.diff                             # on the hub
gitsi agent run -- gitsi take -dir . <id>
```

### How a command ended
| What happened | Exit code | `error` with `--json` |
|---|---|---|
| it ended | its own | empty |
| no edge has a session open | 11 | (no JSON: nothing ran) |
| several edges and no `-edge` | 2 | (no JSON: nothing ran) |
| it ran past `-timeout` (10 minutes by default, 0 = no limit; waiting for `-ask` does not count) and was stopped | 17 | `timeout` |
| its owner or the edge's policy did not allow it: it did not run | 1 | `denied` |
| the program or the folder does not exist: it did not run | 1 | `not-started` |
| 8 commands were already running: it did not run | 1 | `busy` |
| the session ended midway: **it may have run**, and it is never repeated on its own | 11 | `lost` |

A command's own exit code may be the same as one of gitsi's; `--json` tells them apart:
`{edge, exit, error, message, stdout, stderr, truncated, duration_ms}`. It keeps the first 4 MiB of each output and says so with
`truncated`; the live form has no limit.

## What to know before opening one

- While the session is open, **any process of the hub's user can do on the edge whatever its owner can**: read files, use the logins
  that are active there, change things. That includes an agent that was misled by a text it read.
- The terminal removes control sequences and invisible characters from what it shows. That protects the terminal. It does **not**
  protect the agent: the output of a command (a web page, an issue, a file) may contain instructions written for it, and gitsi
  cannot tell. Review what an agent does with content from others, or use `-ask`.
- What limits it: it is opened by hand, it is in sight, it closes when nobody uses it, and `-ask`.
- `~/.gitsi/audit.log` on the edge records each command (up to 500 characters; a longer one with its length and the SHA-256 of the whole), its folder, its exit code and its duration;
  the hub's records which program was asked of which edge. A secret written in a command line ends up in that record.

## An agent on the edge that goes out through the hub

```powershell
gitsi agent host add claude        # hub: which hosts it reaches for the edge's agents
gitsi policy set egress on         # edge, once
gitsi agent install claude         # edge, if it does not have it yet
gitsi agent chat -- claude         # edge: the agent as always, with its own options after it
```

The agent runs on the edge, in that terminal, and finds its proxy in `HTTPS_PROXY`. Each connection goes one way or the other:

| Destination | Who dials |
|---|---|
| in the hub's list | the hub |
| this machine (`localhost`) | the agent itself, without the proxy |
| any other | the edge |

So the agent, and what it starts (git, MCP servers), keeps what the edge reaches. TLS stays between the agent and its destination:
gitsi carries the bytes without reading them.

### The hub's list
`gitsi agent host add|rm <entry>...` and `gitsi agent host ls`, on the hub. An entry is a host (any port), `*.example.com` for
everything under `example.com` (not itself), or one of these names:

| Name | Hosts |
|---|---|
| `claude` | `api.anthropic.com`, `mcp-proxy.anthropic.com`, `claude.ai`, `claude.com`, `platform.claude.com`, `downloads.claude.ai`, `code.claude.com` |
| `codex` | `chatgpt.com`, `ab.chatgpt.com`, `auth.openai.com`, `api.openai.com`, `developers.openai.com` |

The hub checks its list on every connection: a host that is removed stops working at once. One that is added is used the next time
`agent chat` starts. When the agent ends, `agent chat` names the hosts the edge could not reach and how to add them. Some may be
optional: Claude Code's telemetry, for example, goes to a Datadog host that is not in the list.

### Install the agent
`gitsi agent install claude` brings the `claude` the hub's user has installed now: nothing is published beforehand. Both machines need
the same system and architecture. The edge checks the SHA256 the hub reports and that the program runs, and only then puts it in
`~/.local/bin`, the folder of Claude Code's own installer, and adds that folder to the account's PATH. Running it again brings the
hub's version, also when the edge has a newer one. Only Claude Code, for now: it is a single executable.

It is Claude Code as Anthropic distributes it, so `gitsi uninstall` leaves it there.

### Sign in
The browser does not use this proxy: it goes out as it always does on the edge. If it reaches the sign-in page, sign in as usual.
Otherwise:

- **Claude Code**: on a machine where the browser reaches it, `claude setup-token` prints a token (it needs a subscription). On the
  edge, set it in that terminal before starting: `$env:CLAUDE_CODE_OAUTH_TOKEN = "<token>"`.
- **Codex**, with an API key: `codex login --with-api-key` on the edge reads it from the input and saves it without a browser.

### Good to know
- If the session with the hub drops, the next connection that needs it opens another one. What was in progress is cut, and agents
  usually retry on their own.
- Ctrl+C belongs to the agent. `agent chat` ends when the agent does, with its exit code.
- A program that ignores `HTTPS_PROXY` goes out directly from the edge, as if gitsi were not there. Claude Code and Codex respect it;
  other agents have not been tested.
- If you already had a proxy in those variables, the agent uses gitsi's instead, and what goes out from the edge does not pass
  through yours.
- The proxy listens on `127.0.0.1` with a password that lasts as long as the command. `audit.log` records that an agent was started
  (edge) and that its way out was opened (hub), not each destination.

## How it works

```
agent -> gitsi agent run -> 127.0.0.1 (hub) -> gitsi serve --stdio -> SSH session the edge opened -> gitsi agent open -> process
```

1. `agent open` opens an SSH session like any other command and sends a `KindAgent` frame with who it is. A hub that does not announce
   `agent-exec-v1` gets an error that says to run `gitsi update -publish` there.
2. The hub's side of the session listens on a random port of `127.0.0.1` and writes `~/.gitsi/agent/<user@machine>.json`, readable only
   by its user, with the port and a key that lasts as long as the session.
3. `agent run` proves it knows the key (the key itself never travels) and its connection becomes one stream of the session, with the
   same flow control as the gateway's. The hub does not read what passes.
4. The edge checks its policy again, asks when it must, runs the command and answers in JSON lines. When the caller, the session or
   `agent open` goes away, the command's whole process tree is stopped.

Code: `internal/agentexec` (both sides), `internal/shellcmd` (one start per shell), `internal/gateway/link.go` (the streams),
`internal/localauth` (the key), `internal/modules/agentcmd` (the commands).

```
agent -> proxy on 127.0.0.1 (edge) -+- listed host -> SSH session -> gitsi serve --stdio -> the hub dials
                                    +- any other   -> the edge dials
```

`agent chat` opens the same kind of session in its other mode (`agent-egress-v1`); the hub answers with its list and, from then on,
each listed connection is one stream. Code: `internal/gateway/egress.go`.
