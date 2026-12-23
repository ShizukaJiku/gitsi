package provision

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/transport"
)

// withTunnelScanner makes the tunnel present key (or fail when key is empty) and records how it was asked.
func withTunnelScanner(t *testing.T, key string, asked *[]string) {
	t.Helper()
	old := tunnelScanner
	tunnelScanner = func(tunnelHost, command, user string) Scanner {
		return func(_ context.Context, host string, port int) (string, error) {
			*asked = append(*asked, tunnelHost+" "+command+" "+user)
			if key == "" {
				return "", errors.New("websocket: bad handshake")
			}
			return transport.HostKeyName(host, port) + " " + key, nil
		}
	}
	t.Cleanup(func() { tunnelScanner = old })
}

func withLogin(t *testing.T, seen **transport.SSHExec) {
	t.Helper()
	old := initConnectionCheck
	initConnectionCheck = func(_ context.Context, tr *transport.SSHExec) (transport.Result, error) {
		*seen = tr
		tr.Binary = filepath.Join(t.TempDir(), "no-ssh") // what follows must not reach a real ssh
		return transport.Result{Stdout: "gitsi-ok"}, nil
	}
	oldTunnel := tunnelCheck
	tunnelCheck = func(context.Context, config.Hub) error { return nil }
	t.Cleanup(func() { initConnectionCheck, tunnelCheck = old, oldTunnel })
}

var tunnelFlags = []string{"-host", "192.0.2.1", "-user", "ana", "-port", "2222", "-tunnel", "ssh.example.com", "-tunnel-command", "proxy access ssh --hostname %h"}

// Away from the hub's network, setup edge reads the hub's key through the tunnel, checks it against -hostkey and pins it for the
// hub's address: from then on the tunnel requires exactly that key.
func TestSetupEdgePairsThroughTheTunnelWithTheFingerprint(t *testing.T) {
	env, out, home := edgeEnv(t)
	withScanner(t, func(context.Context, string, int) (string, error) { return "", errors.New("timeout") })
	var asked []string
	withTunnelScanner(t, edPub, &asked)
	var tr *transport.SSHExec
	withLogin(t, &tr)
	if err := initCmd(context.Background(), env, append(tunnelFlags, "-hostkey", edFP)); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if len(asked) != 1 || asked[0] != "ssh.example.com proxy access ssh --hostname %h ana" {
		t.Errorf("tunnel asked: %q", asked)
	}
	if !strings.Contains(out.String(), "verified through the tunnel and pinned: "+edFP) {
		t.Errorf("output:\n%s", out)
	}
	if knownFingerprint(filepath.Join(home, ".ssh", "known_hosts"), "192.0.2.1", 2222) != edFP {
		t.Error("the key must be pinned for the hub's address")
	}
	saved, err := config.Load()
	if err != nil || saved.Hub.TunnelHost != "ssh.example.com" || saved.Hub.TunnelCommand != "proxy access ssh --hostname %h" {
		t.Fatalf("configuration: %+v, %v", saved.Hub, err)
	}
	if tr == nil || tr.Proxy == nil || tr.Locate == nil {
		t.Fatalf("the connection test must be able to go through the tunnel: %+v", tr)
	}
}

// Without the fingerprint nothing vouches for what answers behind the tunnel: setup edge stops before writing anything.
func TestSetupEdgeThroughTheTunnelNeedsTheFingerprint(t *testing.T) {
	env, out, home := edgeEnv(t)
	withScanner(t, func(context.Context, string, int) (string, error) { return "", errors.New("timeout") })
	var asked []string
	withTunnelScanner(t, edPub, &asked)
	err := initCmd(context.Background(), env, tunnelFlags)
	if err == nil || !strings.Contains(err.Error(), "-hostkey") {
		t.Fatalf("%v\n%s", err, out)
	}
	if len(asked) != 0 || exists(filepath.Join(home, ".ssh", "known_hosts")) || exists(filepath.Join(home, ".ssh", "config")) {
		t.Error("nothing may be asked or written")
	}
	if p, _ := config.Path(); exists(p) {
		t.Error("the configuration must not be saved")
	}
	// a tunnel that does not reach the hub says so, also before writing anything
	withTunnelScanner(t, "", &asked)
	if err := initCmd(context.Background(), env, append(tunnelFlags, "-hostkey", edFP)); err == nil || !strings.Contains(err.Error(), "through the tunnel (ssh.example.com)") {
		t.Fatalf("tunnel down: %v", err)
	}
	// another key behind the tunnel is refused, also before writing anything
	withTunnelScanner(t, "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA", &asked)
	if err := initCmd(context.Background(), env, append(tunnelFlags, "-hostkey", edFP)); err == nil || !strings.Contains(err.Error(), "does not match") {
		t.Fatalf("another key: %v", err)
	}
	if exists(filepath.Join(home, ".ssh", "known_hosts")) {
		t.Error("another key must not be pinned")
	}
}

// Both halves or neither: half a tunnel would be saved and never used.
func TestSetupEdgeRefusesHalfATunnel(t *testing.T) {
	env, _, _ := edgeEnv(t)
	for _, args := range [][]string{
		{"-host", "192.0.2.1", "-user", "ana", "-tunnel", "ssh.example.com"},
		{"-host", "192.0.2.1", "-user", "ana", "-tunnel-command", "proxy %h"},
		{"-host", "192.0.2.1", "-user", "ana", "-tunnel", "ssh example", "-tunnel-command", "proxy %h"},
		{"-host", "192.0.2.1", "-user", "ana", "-tunnel", "ssh.example.com", "-tunnel-command", " proxy %h"},
	} {
		if err := initCmd(context.Background(), env, args); err == nil {
			t.Errorf("%q: must be refused", args)
		}
	}
	if p, _ := config.Path(); exists(p) {
		t.Error("nothing may be saved")
	}
}

// Pairing again with the same hub on its network keeps its tunnel, as it keeps its addresses.
func TestSetupEdgeAgainKeepsTheTunnel(t *testing.T) {
	env, out, home := edgeEnv(t)
	sshDir := filepath.Join(home, ".ssh")
	if err := os.MkdirAll(sshDir, 0o700); err != nil {
		t.Fatal(err)
	}
	withScanner(t, scanner("[192.0.2.1]:2222 "+edPub, nil))
	var tr *transport.SSHExec
	withLogin(t, &tr)
	if err := initCmd(context.Background(), env, append(tunnelFlags, "-hostkey", edFP)); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if err := initCmd(context.Background(), env, []string{"-host", "192.0.2.1", "-user", "ana", "-port", "2222", "-hostkey", edFP}); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if saved, _ := config.Load(); !saved.Hub.Tunneled() {
		t.Fatalf("the tunnel must be kept: %+v", saved.Hub)
	}
	// another hub does not inherit it
	withScanner(t, scanner("[192.0.2.7]:2222 "+edPub, nil))
	if err := initCmd(context.Background(), env, []string{"-host", "192.0.2.7", "-user", "bob", "-port", "2222", "-hostkey", edFP}); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if saved, _ := config.Load(); saved.Hub.Tunneled() {
		t.Fatalf("another hub must not keep the tunnel: %+v", saved.Hub)
	}
}

// The throwaway known_hosts goes to ssh as one value: unquoted, ssh splits a temporary folder with a space (C:\Users\Jane Doe)
// into two files, writes the key to the first one, outside the folder, and the pairing always fails.
func TestTheTunnelScanPassesItsKnownHostsAsOneValue(t *testing.T) {
	known := filepath.Join("C:", "Users", "Jane Doe", "AppData", "Local", "Temp", "gitsi-hostkey-1", "known_hosts")
	args := tunnelScanArgs(known, "[192.0.2.1]:2222", "proxy %h", "ana@ssh.example.com", 2222)
	if !slices.Contains(args, "IgnoreUnknown=WarnWeakCrypto,UseKeychain") {
		t.Errorf("an ssh older than the options of ~/.ssh/config refuses to start: %q", args)
	}
	want := `UserKnownHostsFile="` + filepath.ToSlash(known) + `"`
	if !slices.Contains(args, want) {
		t.Fatalf("missing %q in %q", want, args)
	}
	for _, w := range []string{"HostKeyAlias=[192.0.2.1]:2222", "ProxyCommand=proxy %h", "PreferredAuthentications=none", "StrictHostKeyChecking=accept-new"} {
		if !slices.Contains(args, w) {
			t.Errorf("missing %q in %q", w, args)
		}
	}
	if got := args[len(args)-3:]; !slices.Equal(got, []string{"--", "ana@ssh.example.com", "exit"}) {
		t.Errorf("target: %q", got)
	}
}

// Paired on the hub's network, setup edge also tries the tunnel and says whether it works: away from home is too late to learn.
func TestSetupEdgeTriesTheTunnelAtHome(t *testing.T) {
	env, out, home := edgeEnv(t)
	if err := os.MkdirAll(filepath.Join(home, ".ssh"), 0o700); err != nil {
		t.Fatal(err)
	}
	withScanner(t, scanner("[192.0.2.1]:2222 "+edPub, nil))
	var tr *transport.SSHExec
	withLogin(t, &tr)
	tunnelCheck = func(_ context.Context, hub config.Hub) error {
		if hub.TunnelHost != "ssh.example.com" {
			t.Errorf("tried %+v", hub)
		}
		return errors.New("websocket: bad handshake")
	}
	if err := initCmd(context.Background(), env, append(tunnelFlags, "-hostkey", edFP)); err != nil {
		t.Fatalf("a tunnel that does not work yet must not fail the pairing: %v\n%s", err, out)
	}
	if !strings.Contains(out.String(), "Tunnel to the hub: it does not work yet") || !strings.Contains(out.String(), "bad handshake") {
		t.Errorf("output:\n%s", out)
	}
	out.Reset()
	tunnelCheck = func(context.Context, config.Hub) error { return nil }
	if err := initCmd(context.Background(), env, append(tunnelFlags, "-hostkey", edFP)); err != nil || !strings.Contains(out.String(), "Tunnel to the hub: OK") {
		t.Fatalf("%v\n%s", err, out)
	}
}

// Without ssh nothing can tell whether the hub answers through its tunnel, and that is said.
func TestTunnelScannerSaysThatSSHIsMissing(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	if _, err := TunnelScanner("ssh.example.com", "proxy %h", "ana")(t.Context(), "192.0.2.1", 22); !errors.Is(err, exec.ErrNotFound) {
		t.Errorf("%v", err)
	}
}
