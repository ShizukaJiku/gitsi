# gitsi roadmap

Planned improvements, in suggested order. When one is done it leaves this list, and whatever it decides goes to `DECISIONS.md`.

1. **Other operating systems (3.0).** Everything in Go, with Windows, Linux and macOS on either side in any pair and the tray on
   all three; `setup hub` on Linux and macOS only does gitsi's own part. The hub and the edge still assume Windows (PowerShell
   for jobs and `run`, the Windows clipboard and tray, OpenSSH Server setup). What exists is the base: the `__hub` contract, the
   hub's system in the configuration and one binary per platform. The protocol and the mailbox are portable; the system-specific
   pieces would sit behind per-platform implementations of the existing interfaces.
2. **Desktop notifications for `watch`**, as an opt-in reaction.
3. **Several hubs (profiles)** selected per command.
4. **Folder sync without Git**, started by the edge, based on manifests and without silent conflicts.
5. **Split `internal/devstack/apply.go`** (about 945 lines; `Engine.Apply` alone is about 190). The 2.0 audit planned a modularity
   refactor of devstack (item Q7); its working branch was never found, so the work was not done and nothing is lost. The
   layering rules hold (checked with `go list`); this is only about reading and testing the deploy flow stage by stage, split by job
   (validate, build, start, rollback) and not by line count.

