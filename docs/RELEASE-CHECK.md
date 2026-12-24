# Checking a release

What the CI proves, and what only a person on real machines can prove. Run the manual part before every tag.

## What the CI proves (every pull request, and on main for the commit a release tags)

The release waits for main's CI run on the tagged commit and runs CI again only when that run is missing or did not pass.

| Job | Proves |
|---|---|
| Windows | gofmt, no third-party dependencies, `go vet`, the tests, the build, and the built binary runs |
| Linux | the tests with the race detector, in random order (`-shuffle=on`), and the built binary runs |
| macOS | `go vet`, the tests with the native pasteboard, and the built binary runs |
| Cross-compile | every target builds: windows, linux and darwin, amd64 and arm64 (vet runs on each system's job) |
| CLI contracts | the black-box lab scenarios against a real OpenSSH on Linux, with an instrumented binary for coverage |
| End-to-end (Windows) | the real binary against a real `sshd` started for the run: every command family, `watch` and the session it shares, and compatibility with gitsi 1.9.0, built from its commit (an edge on it updates from this hub; this edge stops clearly against that hub) |
| Fuzz | the parsers that read foreign bytes (frames, the base64 channel, the `__hub` envelope, archives, clipboard data) survive 20 s of random input |
| govulncheck | no known vulnerability in the standard library in use |
| staticcheck | no dead code, deprecated calls or suspicious constructs, for Windows, Linux and macOS (`staticcheck.conf`) |
| CodeQL | GitHub's security queries over the Go code, on each PR and weekly |
| Coverage | required: 85% of project Go statements, unioned from native Windows, Linux and macOS tests and the instrumented CLI lab |

## What the release workflow proves (on the tag only)

A pull request does not run this: the archives are first built and extracted when the release is tagged, before it is published.

| Job | Proves |
|---|---|
| Package smoke (`verify-packages`) | each native runner verifies all six archive checksums, extracts its platform archive and runs the installed native binary |

## What the CI cannot prove: do it by hand

The package smoke extracts the archive in a temporary directory and runs `gitsi version`; it does not prove the update lifecycle.
On the real hub and the real edge, with the release candidate on both (`gitsi update -publish` on the hub, `gitsi update` on the edge):

- [ ] `gitsi -v check` on the edge: reaches the hub, versions equal, no warning.
- [ ] `scripts/measure-ssh.ps1` on the edge: note the median and the 95th percentile of each phase; compare with the last release.
- [ ] A command through the VPN or the network the company uses (the runner has none): `status`, `repo list`, `send`/`take` of a file of a few MB.
- [ ] From another network, through the hub's real tunnel (the e2e uses a local relay): `setup edge -tunnel ... -hostkey`, then
  `check` and `status` say "through the tunnel", `repo list`, `send`/`take` and `git ls-remote` through the alias; back on the
  hub's network, after 10 minutes, the same commands go direct again.
- [ ] `watch` in the tray: the icon, the menu, a notice and the shared clipboard with a real desktop session.
- [ ] `scripts/e2e-ssh.ps1` on a machine with Docker in Linux-containers mode: the CI's Docker cannot run Linux images, so the devstack mirror
  test (it builds a Linux image through a real sshd) only runs there. Run it twice, once with each ssh client: from PowerShell (Windows' own)
  and from Git Bash (Git's), after checking which one `ssh -V` is in each. They fail in different ways.
- [ ] The hub moves, if the release touches `provision`, `machines` or `connect` (three machines, or two and a virtual one):
  - `setup hub -reserve` on an edge, `check` there, and `gitsi connect <that machine>` from another edge and with the hub off;
  - `move here` with a stack running, a push from a third machine that has not followed yet, and `move here` back;
  - with the hub off: `gitsi send` waits, `move here -force`, the item arrives; then turn the old hub on and check that it stands down and
    that `gitsi status` names what it set aside;
  - `setup hub -reserve -off`: `connect` to it fails, and the user's own key still logs in once sshd is started by hand.
- [ ] `devstack up` of a real project, if the release touches devstack, the gateway or the build proxy.
- [ ] A hub or an edge that is one release behind: the message says which gitsi each machine runs and what to do.
- [ ] After the tag: the release page has the checksums and `gitsi update` on an edge installs the published file.

## Other systems (from 3.0)

Linux and macOS need the same two halves: the CI proves them on a runner of that system, and a person proves each pair of
systems that the runners cannot join (a Windows edge with a Linux hub, and so on). Record here what was tried and on which machines.
