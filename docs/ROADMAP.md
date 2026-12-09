# gitsi roadmap

Planned improvements, in suggested order. When one is done it leaves this list, and whatever it decides goes to `DECISIONS.md`.

1. **Other operating systems (3.0).** Everything in Go, Windows, Linux and macOS on either side in any pair, with the tray on all three;
   `setup hub` on Linux and macOS only does gitsi's own part. 2.0 leaves the base (the `__hub` contract, the hub's system in the
   configuration, one binary per platform) and still needs Windows on both machines. What follows is the 2.0 description: The hub and the edge assume Windows (PowerShell remote scripts, the Windows clipboard, WMI jobs,
   OpenSSH Server setup). The protocol and the mailbox are portable; the Git bridge is not yet (2.1 moves its
   remaining PowerShell), and the system-specific pieces would sit behind per-platform implementations of the existing interfaces.
2. **Desktop notifications for `watch`**, as an opt-in reaction.
3. **Several hubs (profiles)** selected per command.
4. **Folder sync without Git**, started by the edge, based on manifests and without silent conflicts.
