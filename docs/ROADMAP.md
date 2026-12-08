# gitsi roadmap

Planned improvements, in suggested order. When one is done it leaves this list, and whatever it decides goes to `DECISIONS.md`.

1. **Dependencies that only the edge reaches.** Builds on the hub, whatever their tool, may need packages from repositories
   that only the edge's network serves.
   - While an `up` started by the edge runs, the hub opens an HTTP proxy on its loopback, with a password of its own for that
     run, and gives it to the builds of that `up`. It closes with the command.
   - It is a standard HTTP proxy, handed over the standard way: `HTTP_PROXY`/`HTTPS_PROXY` for host commands and for container
     builds (which reach the hub's loopback as `host.docker.internal` under Docker Desktop, with no wider listener). A build
     recipe whose tool ignores those variables translates them into the tool's own settings.
   - The edge offers repositories as gateway targets (exact host and port) for a build consumer, behind the `gateway` policy:
     no commands or policy of its own. For those, a connection travels over the edge's own SSH session and the edge dials
     it. Every other host the proxy dials from the hub.
   - Each connection is recorded as the gateway's are.
   - TLS stays end to end between the build tool and the repository: gitsi reads no content, and the repository's credentials stay
     where the build keeps them.
   - Whatever the build runs (plugins, tests) can use the proxy while it lasts, and reaches only the offered targets.
2. **Other operating systems.** The hub and the edge assume Windows (PowerShell remote scripts, the Windows clipboard, WMI jobs,
   OpenSSH Server setup). The protocol, the mailbox and the Git bridge are portable; the system-specific pieces would sit behind
   per-platform implementations of the existing interfaces.
3. **Desktop notifications for `watch`**, as an opt-in reaction.
4. **Several hubs (profiles)** selected per command.
5. **Folder sync without Git**, started by the edge, based on manifests and without silent conflicts.
