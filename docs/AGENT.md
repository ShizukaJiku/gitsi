# Agent sessions

An agent session lets a coding agent that works on the hub use what only the edge has: its repositories, its network, its logins.
The edge's owner opens it by hand and, while that terminal stays open, the hub runs commands on the edge. The decision behind it is
D43 in [`DECISIONS.md`](DECISIONS.md).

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
running is stopped and the session reconnects on its own.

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
  for data fails instead of waiting. When a command ends, whatever it left running ends too.
- **Output is live**, as UTF-8 text with LF line ends. It is text: bring a binary file with the mailbox.
- For something long, leave `gitsi agent run` in the background the way any other program is; up to 8 run at once. Stopping it stops
  the command on the edge.
- With several edges open, choose one: `-edge <user@machine>`.

### Files
Through the mailbox, which needs the edge's `send` (to bring) and `take` (to take) features:

```powershell
gitsi agent run -- gitsi send report.pdf          # prints the item's id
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
- `~/.gitsi/audit.log` on the edge records each command whole (up to 500 characters), its folder, its exit code and its duration;
  the hub's records which program was asked of which edge. A secret written in a command line ends up in that record.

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
