package hubssh

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/config"
)

func TestNewCarriesEverythingTheConfigurationSays(t *testing.T) {
	h := config.Hub{Host: "192.0.2.3", User: "user", Port: 2222, KeyFile: `C:\keys\gitsi_ed25519`, OS: "windows", Alias: "gitsi-hub",
		Addresses: []string{"192.0.2.3", "192.0.2.4"}}
	s := New(h)
	if s.Host != h.Host || s.User != h.User || s.Port != h.Port || s.KeyFile != h.KeyFile || s.OS != h.OS {
		t.Fatalf("%+v from %+v", s, h)
	}
	if s.Locate != nil || s.Trace != nil || s.Proxy != nil {
		t.Fatal("finding another address and tracing are the caller's choice, not the constructor's; no tunnel configured, none set")
	}
	home, _ := os.UserHomeDir()
	if s.KnownHosts != filepath.Join(home, ".ssh", "known_hosts") {
		t.Fatalf("known_hosts %q: it must be the one gitsi reads to recognize the hub", s.KnownHosts)
	}
	h.TunnelHost, h.TunnelCommand = "ssh.example.com", "proxy %h"
	if p := New(h).Proxy; p == nil || p.Host != h.TunnelHost || p.Command != h.TunnelCommand {
		t.Fatalf("the tunnel must reach the transport: %+v", p)
	}
	h.TunnelCommand = ""
	if New(h).Proxy != nil {
		t.Fatal("half a tunnel is no tunnel")
	}
}

// Every way of reaching a hub over ssh is built by New: whatever the configuration adds to the connection (a tunnel) then reaches
// every command, setup and diagnosis alike, instead of the one place someone remembered.
func TestOnlyNewBuildsTheSSHTransport(t *testing.T) {
	root := filepath.Join("..", "..")
	var offenders []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if name := d.Name(); name == ".git" || name == ".claude" || name == "node_modules" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		slash := filepath.ToSlash(path)
		if strings.Contains(slash, "/internal/hubssh/") || strings.Contains(slash, "/internal/transport/") {
			return nil
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if strings.Contains(string(b), "transport.SSHExec{") {
			offenders = append(offenders, slash)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(offenders) > 0 {
		t.Fatalf("build the ssh transport with hubssh.New, not by hand: %v", offenders)
	}
}

// Tunnel goes through the tunnel whatever answers, so a check at home can try the way the edge takes away from home.
func TestTunnelAlwaysGoesThroughTheTunnel(t *testing.T) {
	h := config.Hub{Host: "192.0.2.1", User: "ana", TunnelHost: "ssh.example.com", TunnelCommand: "proxy %h"}
	s := Tunnel(h)
	if s.Settle(context.Background()) != "192.0.2.1" || !s.Tunneling() {
		t.Fatal("it must go through the tunnel, naming the hub by its address")
	}
	if Tunnel(config.Hub{Host: "192.0.2.1", User: "ana"}) != nil {
		t.Fatal("without a tunnel there is nothing to try")
	}
}
