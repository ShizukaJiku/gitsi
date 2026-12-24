package transport

import (
	"context"
	"github.com/ShizukaJiku/gitsi/internal/fault"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
)

// Invariant (the edge exposes nothing): tunnels always bind to 127.0.0.1 and never use -R or GatewayPorts.
func TestForwardArgsLoopbackOnly(t *testing.T) {
	s := &SSHExec{Host: "192.0.2.10", User: "user", KeyFile: "k"}
	args, err := s.forwardArgs(s.way(), []Forward{{LocalPort: 5432, RemotePort: 5432}, {LocalPort: 6379, RemoteHost: "127.0.0.1", RemotePort: 6379}})
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(args, " ")
	for _, bad := range []string{" -R", "-g", "GatewayPorts", "0.0.0.0", "-D"} {
		if strings.Contains(joined, bad) {
			t.Fatalf("forbidden argument %q in: %s", bad, joined)
		}
	}
	if !strings.Contains(joined, "-L 127.0.0.1:5432:127.0.0.1:5432") || !strings.Contains(joined, "-L 127.0.0.1:6379:127.0.0.1:6379") {
		t.Fatalf("the expected -L are missing: %s", joined)
	}
	// ssh keeps the first IgnoreUnknown only, and it covers what comes after it
	if ignore := strings.Index(joined, ",ObscureKeystrokeTiming "); strings.Count(joined, "IgnoreUnknown=") != 1 || ignore < 0 ||
		ignore > strings.Index(joined, "-o ObscureKeystrokeTiming=no") {
		t.Fatalf("the tunnel must turn off the keystroke delay, also with an older ssh: %s", joined)
	}
	if args[len(args)-1] != "user@192.0.2.10" {
		t.Fatalf("the target must go last: %v", args)
	}
}

func TestForwardArgsValidation(t *testing.T) {
	s := &SSHExec{Host: "h", User: "u"}
	if _, err := s.forwardArgs(s.way(), nil); err == nil {
		t.Fatal("no tunnels must fail")
	}
	if _, err := s.forwardArgs(s.way(), []Forward{{LocalPort: 0, RemotePort: 1}}); err == nil {
		t.Fatal("an invalid local port must fail")
	}
}

func TestRunArgs(t *testing.T) {
	s := &SSHExec{Host: "h", User: "u", Port: 2222, KeyFile: "key"}
	a := strings.Join(s.runArgs(s.way(), "echo hi"), " ")
	for _, want := range []string{"BatchMode=yes", "-o IgnoreUnknown=WarnWeakCrypto,UseKeychain,ObscureKeystrokeTiming -o WarnWeakCrypto=no", "-i key", "-p 2222", "u@h", "echo hi"} {
		if !strings.Contains(a, want) {
			t.Fatalf("missing %q in %s", want, a)
		}
	}
}

func TestFetchArgsShareBaseOptionsAndUseScpPortFlag(t *testing.T) {
	s := &SSHExec{Host: "h", User: "u", Port: 2200, KeyFile: "k"}
	got := strings.Join(s.fetchArgs(s.way(), "C:/x/gitsi.exe", "dst", false), " ")
	for _, want := range []string{"BatchMode=yes", "IdentitiesOnly=yes", "-i k", "-P 2200", "u@h:C:/x/gitsi.exe dst"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in %s", want, got)
		}
	}
	if strings.Contains(got, " -p ") {
		t.Error("scp uses -P, not -p")
	}
}

// Second barrier against a user or host starting with a dash: "--" right before the target, in ssh, tunnels and scp.
func TestTargetAlwaysFollowsEndOfOptions(t *testing.T) {
	s := &SSHExec{Host: "h", User: "-oProxyCommand", KeyFile: "k"}
	fw, err := s.forwardArgs(s.way(), []Forward{{LocalPort: 1, RemotePort: 2}})
	if err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		args   []string
		target string
	}{
		"run":     {s.runArgs(s.way(), "echo hi"), "-oProxyCommand@h"},
		"forward": {fw, "-oProxyCommand@h"},
		"fetch":   {s.fetchArgs(s.way(), "C:/x", "dst", false), "-oProxyCommand@h:C:/x"},
	} {
		i := indexOf(c.args, c.target)
		if i < 1 || c.args[i-1] != "--" {
			t.Errorf("%s: the target must come right after --: %q", name, c.args)
		}
		if j := indexOf(c.args, "--"); j != i-1 {
			t.Errorf("%s: a single -- and no option after it: %q", name, c.args)
		}
	}
}

func indexOf(a []string, v string) int {
	for i, x := range a {
		if x == v {
			return i
		}
	}
	return -1
}

func TestLegacySCP(t *testing.T) {
	for v, want := range map[string]bool{
		"OpenSSH_for_Windows_8.1p1, LibreSSL 3.0.2": true,
		"OpenSSH_for_Windows_7.7p1, LibreSSL 2.6.5": true,
		"OpenSSH_8.9p1 Ubuntu-3, OpenSSL 3.0.2":     true,
		"OpenSSH_for_Windows_9.5p2, LibreSSL 3.8.2": false,
		"OpenSSH_10.0p2, OpenSSL 3.5.0":             false,
		"":                                          false, // unknown: modern (current behavior)
		"some other ssh 1.0":                        false,
	} {
		if got := legacySCP(v); got != want {
			t.Errorf("%q => %v, want %v", v, got, want)
		}
	}
}

// Old scp sends the remote path through the hub's shell: a path with spaces must be quoted there, and only there (in SFTP mode
// the quotes would become part of the name).
func TestFetchArgsQuotesPathsWithSpacesOnlyForLegacySCP(t *testing.T) {
	s := &SSHExec{Host: "h", User: "u"}
	remote := "C:/Users/Juan Perez/gitsi/gitsi.exe"
	if a := s.fetchArgs(s.way(), remote, "dst", true); indexOf(a, `u@h:"`+remote+`"`) < 0 {
		t.Errorf("legacy: not quoted: %q", a)
	}
	if a := s.fetchArgs(s.way(), remote, "dst", false); indexOf(a, "u@h:"+remote) < 0 {
		t.Errorf("sftp: it must go as is: %q", a)
	}
	if a := s.fetchArgs(s.way(), "C:/x/gitsi.exe", "dst", true); indexOf(a, "u@h:C:/x/gitsi.exe") < 0 {
		t.Errorf("legacy without spaces: unchanged: %q", a)
	}
}

// End to end with a fake scp that records its arguments: the version is only asked when the path has spaces, and it decides the
// quoting.
func TestFetchAsksTheVersionOnlyForPathsWithSpaces(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("uses a .cmd")
	}
	dir := t.TempDir()
	argsFile := filepath.Join(dir, "args.txt")
	scp := filepath.Join(dir, "fake-scp.cmd")
	if err := os.WriteFile(scp, []byte("@echo off\r\necho %*> \""+argsFile+"\"\r\nexit /b 0\r\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	version, asked := "", 0
	old := sshVersion
	sshVersion = func(context.Context, string) string { asked++; return version }
	t.Cleanup(func() { sshVersion = old })

	s := &SSHExec{Host: "h", User: "u", SCPBinary: scp}
	fetch := func(remote string) string {
		t.Helper()
		if err := s.Fetch(context.Background(), remote, "dst"); err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(argsFile)
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(b))
	}
	if got := fetch("C:/x/gitsi.exe"); asked != 0 || !strings.Contains(got, "-- u@h:C:/x/gitsi.exe dst") {
		t.Fatalf("without spaces: asked=%d args=%s", asked, got)
	}
	// The .cmd sees the raw command line, as Go escapes it for Windows: scp's C runtime turns `"u@h:\"C:/a b/x\""` back into the
	// single argument u@h:"C:/a b/x".
	version = "OpenSSH_for_Windows_8.1p1, LibreSSL 3.0.2"
	if got := fetch("C:/a b/gitsi.exe"); asked != 1 || !strings.Contains(got, `-- "u@h:\"C:/a b/gitsi.exe\"" dst`) {
		t.Fatalf("legacy: asked=%d args=%s", asked, got)
	}
	version = "OpenSSH_for_Windows_9.5p2, LibreSSL 3.8.2"
	if got := fetch("C:/a b/gitsi.exe"); asked != 2 || !strings.Contains(got, `-- "u@h:C:/a b/gitsi.exe" dst`) {
		t.Fatalf("sftp: asked=%d args=%s", asked, got)
	}
}

// A hub that moved is looked for before every connection, so a watch or a tunnel that reconnects finds it too.
func TestEveryConnectionSettlesTheAddress(t *testing.T) {
	calls := 0
	s := &SSHExec{Host: "192.0.2.1", User: "ana", Binary: "gitsi-no-such-ssh", SCPBinary: "gitsi-no-such-scp",
		Locate: func(_ context.Context, current string) (string, bool) {
			if calls++; calls == 1 && current != "192.0.2.1" {
				t.Errorf("current address: %s", current)
			}
			return "192.0.2.2", true
		}}
	ctx := context.Background()
	_, _ = s.Run(ctx, "x")
	_, _ = s.Stream(ctx, "x")
	_, _ = s.Forward(ctx, []Forward{{LocalPort: 1, RemotePort: 1}})
	_ = s.Fetch(ctx, "a", "b")
	_, _ = s.Exec(ctx, "x", nil, nil)
	if calls != 5 || s.target(s.way()) != "ana@192.0.2.2" {
		t.Errorf("%d looks, target %s", calls, s.target(s.way()))
	}
}

// When no address answers and a tunnel is configured, runs go to the tunnel's host through its command, and the hub must present
// the key already known for its address: a tunnel never makes ssh accept a new one.
func TestARunWithNoAnswerGoesThroughTheTunnel(t *testing.T) {
	for _, tc := range []struct {
		port  int
		alias string
	}{{0, "192.0.2.1"}, {22, "192.0.2.1"}, {2222, "[192.0.2.1]:2222"}} {
		s := &SSHExec{Host: "192.0.2.1", User: "u", Port: tc.port, KeyFile: "k", Proxy: &Proxy{Host: "ssh.example.com", Command: `"C:/a b/proxy.exe" %h %p`},
			Locate: func(context.Context, string) (string, bool) { return "192.0.2.1", false }}
		if got := s.Settle(context.Background()); got != "192.0.2.1" || !s.Tunneling() {
			t.Fatalf("settled %s, tunneling %v: the hub keeps its address as its name", got, s.Tunneling())
		}
		args := s.runArgs(s.way(), "x")
		joined := strings.Join(args, " ")
		for _, want := range []string{`ProxyCommand="C:/a b/proxy.exe" %h %p`, "HostKeyAlias=" + tc.alias, "StrictHostKeyChecking=yes", "-- u@ssh.example.com x"} {
			if !strings.Contains(joined, want) {
				t.Errorf("port %d: missing %q in %s", tc.port, want, joined)
			}
		}
		if strings.Contains(joined, "accept-new") {
			t.Errorf("port %d: a tunnel must not accept a new host key: %s", tc.port, joined)
		}
		if !slices.Contains(args, `ProxyCommand="C:/a b/proxy.exe" %h %p`) {
			t.Errorf("the command must be one argument: %q", args)
		}
	}
}

func TestAnAnsweringAddressDoesNotUseTheTunnel(t *testing.T) {
	s := &SSHExec{Host: "192.0.2.1", User: "u", Proxy: &Proxy{Host: "ssh.example.com", Command: "proxy %h"},
		Locate: func(context.Context, string) (string, bool) { return "192.0.2.2", true }}
	s.Settle(context.Background())
	joined := strings.Join(s.runArgs(s.way(), "x"), " ")
	if s.Tunneling() || strings.Contains(joined, "ProxyCommand") || strings.Contains(joined, "HostKeyAlias") || !strings.Contains(joined, "u@192.0.2.2") {
		t.Fatalf("tunneling %v: %s", s.Tunneling(), joined)
	}
	// and without a tunnel, a hub that does not answer is still asked directly: its error explains itself
	s = &SSHExec{Host: "192.0.2.1", User: "u", Locate: func(context.Context, string) (string, bool) { return "192.0.2.1", false }}
	s.Settle(context.Background())
	if s.Tunneling() || !strings.Contains(strings.Join(s.runArgs(s.way(), "x"), " "), "u@192.0.2.1") {
		t.Fatal("no tunnel configured, no tunnel used")
	}
}

// ssh checks the hub's key in the known_hosts gitsi itself reads to recognize the hub (its own home folder), quoted when the path
// has spaces: Windows' OpenSSH would otherwise use the profile's file whatever the environment says.
func TestTheKnownHostsFileIsGitsis(t *testing.T) {
	s := &SSHExec{Host: "h", User: "u", KnownHosts: filepath.FromSlash("C:/Users/Jane Doe/.ssh/known_hosts")}
	args := s.runArgs(s.way(), "x")
	if !slices.Contains(args, `UserKnownHostsFile="C:/Users/Jane Doe/.ssh/known_hosts"`) {
		t.Fatalf("%q", args)
	}
	s.KnownHosts = filepath.FromSlash("C:/Users/u/.ssh/known_hosts")
	if !slices.Contains(s.runArgs(s.way(), "x"), "UserKnownHostsFile=C:/Users/u/.ssh/known_hosts") {
		t.Fatalf("%q", s.runArgs(s.way(), "x"))
	}
	if s.KnownHosts = ""; strings.Contains(strings.Join(s.runArgs(s.way(), "x"), " "), "UserKnownHostsFile") {
		t.Fatal("without one, ssh's own default")
	}
}

// Through the tunnel a failure names it: "could not connect to 192.0.2.1" would send the user to check a network the edge is not on.
func TestAFailureThroughTheTunnelNamesIt(t *testing.T) {
	s := &SSHExec{Host: "192.0.2.1", User: "u", Port: 2222, Proxy: &Proxy{Host: "ssh.example.com", Command: "proxy %h"},
		Locate: func(context.Context, string) (string, bool) { return "192.0.2.1", false }}
	s.Settle(context.Background())
	for _, tc := range []struct{ stderr, msg, hint string }{
		{"websocket: bad handshake\r\nConnection closed by UNKNOWN port 65535", "through the tunnel (ssh.example.com)", "hub.tunnel_command"},
		{"kex_exchange_identification: Connection closed by remote host", "through the tunnel (ssh.example.com)", "access has not expired"},
		{"No ED25519 host key is known for [192.0.2.1]:2222 and you have requested strict checking.\r\nHost key verification failed.", "is not known on this machine", "-hostkey"},
	} {
		e := s.classify(s.way(), tc.stderr)
		if e == nil || !strings.Contains(e.Msg, tc.msg) || !strings.Contains(e.Hint, tc.hint) {
			t.Errorf("%q: %+v", tc.stderr, e)
		}
	}
	// what has nothing to do with the way there keeps its own explanation
	if e := s.classify(s.way(), "Permission denied (publickey)."); e == nil || e.Kind != fault.Auth {
		t.Errorf("auth: %+v", e)
	}
	// and without the tunnel the address is named as before
	direct := &SSHExec{Host: "192.0.2.1", User: "u", Proxy: s.Proxy}
	if e := direct.classify(direct.way(), "ssh: connect to host 192.0.2.1 port 22: Connection timed out"); e == nil || strings.Contains(e.Msg, "tunnel") {
		t.Errorf("direct: %+v", e)
	}
}

// Recheck asks again, ignoring any memory, whether the hub answers on its address while the connections go through the tunnel:
// a long session (watch) uses it to come back to the hub's network.
func TestRecheckComesBackFromTheTunnel(t *testing.T) {
	answers := false
	probes := 0
	s := &SSHExec{Host: "192.0.2.1", User: "u", Proxy: &Proxy{Host: "ssh.example.com", Command: "proxy %h"},
		Locate: func(context.Context, string) (string, bool) { return "192.0.2.1", false },
		Probe: func(_ context.Context, current string) (string, bool) {
			probes++
			if current != "192.0.2.1" {
				t.Errorf("probed from %s", current)
			}
			return "192.0.2.2", answers
		}}
	if s.Recheck(context.Background()) {
		t.Fatal("not through the tunnel yet: nothing to come back from")
	}
	if probes != 0 {
		t.Fatal("a direct route is not probed")
	}
	s.Settle(context.Background())
	if s.Recheck(context.Background()) || !s.Tunneling() {
		t.Fatal("the address does not answer: still the tunnel")
	}
	answers = true
	if !s.Recheck(context.Background()) || s.Tunneling() || !strings.Contains(strings.Join(s.runArgs(s.way(), "x"), " "), "u@192.0.2.2") {
		t.Fatalf("back on the hub's network: tunneling %v, %q", s.Tunneling(), s.runArgs(s.way(), "x"))
	}
}

// One ssh run takes one route: while another connection of the same transport switches between the address and the tunnel
// (watch dials several sessions at once), the arguments of a run never mix the tunnel's options with the address, or the address
// with accept-new and the tunnel's host.
func TestARunNeverMixesTwoRoutes(t *testing.T) {
	var flip atomic.Bool
	s := &SSHExec{Host: "192.0.2.1", User: "u", Proxy: &Proxy{Host: "ssh.example.com", Command: "proxy %h"},
		Locate: func(_ context.Context, current string) (string, bool) { return current, flip.Load() }}
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			default:
				flip.Store(!flip.Load())
				s.Settle(context.Background())
			}
		}
	}()
	defer func() { close(stop); <-done }()
	for i := 0; i < 20000; i++ {
		check := func(what string, a []string) {
			joined := strings.Join(a, " ")
			tunnel := strings.Contains(joined, "ProxyCommand=")
			if tunnel != strings.Contains(joined, "u@ssh.example.com") || tunnel == strings.Contains(joined, "accept-new") {
				t.Fatalf("%s mixes two routes: %s", what, joined)
			}
		}
		check("run", s.runArgs(s.way(), "echo"))
		f, _ := s.forwardArgs(s.way(), []Forward{{LocalPort: 1, RemotePort: 2}})
		check("forward", f)
		check("fetch", s.fetchArgs(s.way(), "/a", "b", false))
	}
}

// A run that could not reach the hub through the tunnel lets the next connection ask the addresses again: the tunnel may be
// down while the hub's network answers, and the memory must not keep every command on it.
func TestAnUnreachableTunnelExpiresTheRoute(t *testing.T) {
	expired := 0
	s := &SSHExec{Host: "192.0.2.1", User: "u", Proxy: &Proxy{Host: "ssh.example.com", Command: "proxy %h"},
		Locate: func(context.Context, string) (string, bool) { return "192.0.2.1", false },
		Expire: func(current string) {
			if current == "192.0.2.1" {
				expired++
			}
		}}
	s.Settle(context.Background())
	if s.classify(s.way(), "Permission denied (publickey)."); expired != 0 {
		t.Fatal("a refused key is not the way there")
	}
	if s.classify(s.way(), "kex_exchange_identification: Connection closed by remote host"); expired != 1 {
		t.Fatalf("an unreachable tunnel expires the route: %d", expired)
	}
}

// Away from home another machine may answer on the hub's address: a direct run that meets another key, or no ssh, takes the
// tunnel next time when the hub has one. Without a tunnel, or for a refused key, nothing changes.
func TestADirectFailureTakesTheTunnelNextTime(t *testing.T) {
	detoured := 0
	s := &SSHExec{Host: "192.0.2.1", User: "u", Proxy: &Proxy{Host: "ssh.example.com", Command: "proxy %h"},
		Locate: func(_ context.Context, current string) (string, bool) { return current, true },
		Detour: func(current string) {
			if current == "192.0.2.1" {
				detoured++
			}
		}}
	s.Settle(context.Background())
	if s.classify(s.way(), "Permission denied (publickey)."); detoured != 0 {
		t.Fatal("a refused key is not the way there")
	}
	if s.classify(s.way(), "@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@\r\n@    WARNING: REMOTE HOST IDENTIFICATION HAS CHANGED!     @"); detoured != 1 {
		t.Fatalf("another key at the address: %d", detoured)
	}
	if fault.Permanent(s.classify(s.way(), "Host key verification failed.")) || detoured != 2 {
		t.Fatal("a session that reconnects goes on: its next connection takes the tunnel")
	}
	detoured = 1
	if s.classify(s.way(), "ssh: connect to host 192.0.2.1 port 22: Connection timed out"); detoured != 2 {
		t.Fatalf("no ssh at the address: %d", detoured)
	}
	plain := &SSHExec{Host: "192.0.2.1", User: "u", Detour: s.Detour}
	if plain.classify(plain.way(), "ssh: connect to host 192.0.2.1 port 22: Connection timed out"); detoured != 2 {
		t.Fatal("without a tunnel there is nowhere else to go")
	}
}

// git hands the line to sh: each argument must arrive whole, whatever the paths hold.
func TestGitSSHCommandSurvivesTheShell(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("requires sh")
	}
	s := &SSHExec{Host: "192.0.2.1", User: "ana", Port: 2222, KeyFile: filepath.Join("k", "O'Brien", "my keys", "id"),
		KnownHosts: filepath.Join("k", "O'Brien", "my hosts"), Proxy: &Proxy{Host: "hub.example", Command: `access --name 'my hub' %h`}}
	for _, s.tunneled = range []bool{false, true} {
		line := s.GitSSHCommand()
		out, err := exec.Command(sh, "-c", `ssh() { printf '%s\n' "$@"; }; `+line).Output()
		if err != nil {
			t.Fatalf("%v: %s", err, line)
		}
		want := s.options(s.way())
		if i := slices.Index(want, "-i"); i < 0 {
			t.Fatalf("no key: %q", want)
		} else {
			want[i+1] = "k/O'Brien/my keys/id"
		}
		if got := strings.Split(strings.TrimSuffix(string(out), "\n"), "\n"); !slices.Equal(got, want) {
			t.Errorf("tunneled %v: sh reads\n%q, want\n%q", s.tunneled, got, want)
		}
	}
}

// ssh -G must see the options of a real run, and nothing after the target's --.
func TestConfigArgsAreTheOptionsOfARun(t *testing.T) {
	s := &SSHExec{Host: "192.0.2.1", User: "ana", KeyFile: "k", Proxy: &Proxy{Host: "hub.example", Command: "access %h"}}
	for host, tunneled := range map[string]bool{"192.0.2.1": false, "hub.example": true} {
		s.tunneled = tunneled
		want := append(s.options(s.way()), "-G", "--", "ana@"+host)
		if got := s.ConfigArgs(); !slices.Equal(got, want) {
			t.Errorf("%q, want %q", got, want)
		}
	}
}

// scp ends the host at the first colon unless it is in brackets.
func TestFetchBracketsAnIPv6Hub(t *testing.T) {
	s := &SSHExec{Host: "2001:db8::1", User: "ana"}
	if args := s.fetchArgs(s.way(), "C:/x", "dst", false); indexOf(args, "ana@[2001:db8::1]:C:/x") < 0 {
		t.Fatalf("%q", args)
	}
}

// Without a tunnel to take, or through it, another key is not the hub: nothing goes on by itself.
func TestAnotherKeyStopsWhenThereIsNoOtherWay(t *testing.T) {
	const changed = "Host key verification failed."
	plain := &SSHExec{Host: "192.0.2.1", User: "u", Detour: func(string) {}}
	through := &SSHExec{Host: "192.0.2.1", User: "u", Detour: func(string) {}, Proxy: &Proxy{Host: "ssh.example.com", Command: "p"}, tunneled: true}
	for _, s := range []*SSHExec{plain, through} {
		if !fault.Permanent(s.classify(s.way(), changed)) {
			t.Errorf("tunneled %v: it must stop", s.tunneled)
		}
	}
}
