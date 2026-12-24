package provision

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/transport"
)

// tunneledHub is an edge configured with a tunnel whose hub answers, or not, on 127.0.0.1:port. It returns the hub, the ssh
// folder and a switch that makes the address answer.
func tunneledHub(t *testing.T) (config.Hub, string, func()) {
	t.Helper()
	env, _, home := edgeEnv(t)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	l.Close() // nothing answers there until open is called
	open := func() {
		l, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(port))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { l.Close() })
	}
	hub := config.Hub{Host: "127.0.0.1", User: "ana", Port: port, KeyFile: "k", Alias: "gitsi-hub",
		TunnelHost: "ssh.example.com", TunnelCommand: "proxy access ssh --hostname %h"}
	if err := env.Config.Update(func(c *config.Config) error { c.Role = config.RoleEdge; c.Hub = hub; return nil }); err != nil {
		t.Fatal(err)
	}
	sshDir := filepath.Join(home, ".ssh")
	if err := os.MkdirAll(sshDir, 0o700); err != nil {
		t.Fatal(err)
	}
	return hub, sshDir, open
}

func sshConfigOf(t *testing.T, sshDir string) string {
	t.Helper()
	b, _ := os.ReadFile(filepath.Join(sshDir, "config"))
	return string(b)
}

func withRouteClock(t *testing.T, at *time.Time) {
	t.Helper()
	old := routeNow
	routeNow = func() time.Time { return *at }
	t.Cleanup(func() { routeNow = old })
}

// When the hub does not answer on its address, the tunnel is used, remembered, and git's ~/.ssh/config block goes through it too,
// with the key known for the address: git, docker and `ssh gitsi-hub` then reach the hub from another network as gitsi does.
func TestNoAnswerGoesThroughTheTunnelAndGitFollows(t *testing.T) {
	hub, sshDir, _ := tunneledHub(t)
	host, direct := LocateHub(context.Background(), hub)
	if host != hub.Host || direct {
		t.Fatalf("host %s, direct %v", host, direct)
	}
	block := sshConfigOf(t, sshDir)
	for _, want := range []string{"HostName ssh.example.com", "ProxyCommand proxy access ssh --hostname %h",
		"HostKeyAlias [127.0.0.1]:" + strconv.Itoa(hub.Port), "StrictHostKeyChecking yes"} {
		if !strings.Contains(block, want) {
			t.Errorf("missing %q in:\n%s", want, block)
		}
	}
	if strings.Contains(block, "accept-new") {
		t.Errorf("through a tunnel git must not accept a new key:\n%s", block)
	}
}

// The tunnel is remembered for a while, so a command away from home does not wait for the LAN first; after that the LAN is asked
// again, and once the hub answers there everything goes back to it.
func TestTheTunnelIsRememberedForAWhileThenTheLANIsAskedAgain(t *testing.T) {
	hub, sshDir, open := tunneledHub(t)
	clock := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	withRouteClock(t, &clock)
	if _, direct := LocateHub(context.Background(), hub); direct {
		t.Fatal("nothing answers: the tunnel")
	}
	open()
	clock = clock.Add(routeMemory - time.Minute)
	if _, direct := LocateHub(context.Background(), hub); direct {
		t.Fatal("within the memory the LAN is not asked: the tunnel still")
	}
	clock = clock.Add(2 * time.Minute)
	if _, direct := LocateHub(context.Background(), hub); !direct {
		t.Fatal("after the memory the LAN is asked again, and it answers")
	}
	block := sshConfigOf(t, sshDir)
	if strings.Contains(block, "ProxyCommand") || strings.Contains(block, "HostKeyAlias") || !strings.Contains(block, "HostName 127.0.0.1") {
		t.Errorf("git must go back to the address:\n%s", block)
	}
}

// Without a tunnel nothing changes: a hub that does not answer is still asked directly, and nothing is remembered.
func TestWithoutATunnelNothingIsRemembered(t *testing.T) {
	hub, sshDir, _ := tunneledHub(t)
	hub.TunnelHost, hub.TunnelCommand = "", ""
	if host, direct := LocateHub(context.Background(), hub); host != hub.Host || !direct {
		t.Fatalf("host %s, direct %v: without addresses or a tunnel, nothing is probed", host, direct)
	}
	if p, _ := routePath(); exists(p) || exists(filepath.Join(sshDir, "config")) {
		t.Error("nothing must be written")
	}
}

// A remembered tunnel belongs to one hub: an edge paired with another one asks its LAN first.
func TestARememberedTunnelIsForItsOwnHub(t *testing.T) {
	hub, _, open := tunneledHub(t)
	LocateHub(context.Background(), hub)
	open()
	other := hub
	other.User = "bob"
	if _, direct := LocateHub(context.Background(), other); !direct {
		t.Fatal("another hub's tunnel must not be used")
	}
}

// The transport gitsi builds for an edge follows the route: through the tunnel while the hub's address does not answer.
func TestHubTransportGoesThroughTheTunnel(t *testing.T) {
	hub, _, open := tunneledHub(t)
	s := HubTransport(hub)
	if s.Settle(context.Background()); !s.Tunneling() {
		t.Fatal("nothing answers: through the tunnel")
	}
	open()
	if err := os.Remove(mustRoutePath(t)); err != nil {
		t.Fatal(err)
	}
	if s.Settle(context.Background()); s.Tunneling() {
		t.Fatal("the address answers: directly")
	}
	plain := hub
	plain.TunnelHost, plain.TunnelCommand = "", ""
	if HubTransport(plain).Locate != nil {
		t.Error("without addresses or a tunnel there is nothing to look for")
	}
}

func mustRoutePath(t *testing.T) string {
	t.Helper()
	p, err := routePath()
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// ProbeHub asks the addresses whatever is remembered: away from home it renews the memory, so short commands do not wait for the
// LAN while watch keeps asking; back home it forgets the tunnel and git's block goes direct again.
func TestProbeHubRenewsTheTunnelOrComesBack(t *testing.T) {
	hub, sshDir, open := tunneledHub(t)
	clock := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	withRouteClock(t, &clock)
	if _, direct := ProbeHub(context.Background(), hub); direct {
		t.Fatal("nothing answers")
	}
	clock = clock.Add(routeMemory - time.Minute)
	if _, direct := ProbeHub(context.Background(), hub); direct {
		t.Fatal("still nothing")
	}
	clock = clock.Add(5 * time.Minute) // past the first memory, within the renewed one
	if !readRoute().recent(hub) {
		t.Fatal("the probe must renew the memory")
	}
	open()
	if host, direct := ProbeHub(context.Background(), hub); !direct || host != hub.Host {
		t.Fatalf("the address answers: %s %v", host, direct)
	}
	if throughTunnel(hub) || strings.Contains(sshConfigOf(t, sshDir), "ProxyCommand") {
		t.Fatal("back home the tunnel is forgotten and git goes direct")
	}
	if HubTransport(hub).Probe == nil {
		t.Error("the transport of a hub with a tunnel can come back")
	}
	plain := hub
	plain.TunnelHost, plain.TunnelCommand = "", ""
	if HubTransport(plain).Recheck(context.Background()) {
		t.Error("without a tunnel there is nothing to come back from")
	}
}

// A tunnel that failed is not trusted for the rest of the memory: the next command asks the addresses, and back home git's block
// goes direct again.
func TestAFailedTunnelIsAskedAgain(t *testing.T) {
	hub, sshDir, open := tunneledHub(t)
	clock := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	withRouteClock(t, &clock)
	if _, direct := LocateHub(context.Background(), hub); direct {
		t.Fatal("nothing answers")
	}
	tr := HubTransport(hub)
	if tr.Expire == nil {
		t.Fatal("the transport of a hub with a tunnel can expire its route")
	}
	tr.Expire(hub.Host)
	if readRoute().recent(hub) || !throughTunnel(hub) {
		t.Fatal("the memory expires but still says the tunnel was the way")
	}
	open()
	if host, direct := LocateHub(context.Background(), hub); !direct || host != hub.Host {
		t.Fatalf("the address answers: %s %v", host, direct)
	}
	if strings.Contains(sshConfigOf(t, sshDir), "ProxyCommand") {
		t.Fatal("git goes direct again")
	}
}

// A direct run that failed at the hub's address sends the next commands, and git, through the tunnel.
func TestADirectFailureRemembersTheTunnel(t *testing.T) {
	hub, sshDir, open := tunneledHub(t)
	clock := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	withRouteClock(t, &clock)
	open()
	if _, direct := LocateHub(context.Background(), hub); !direct {
		t.Fatal("the address answers")
	}
	tr := HubTransport(hub)
	if tr.Detour == nil {
		t.Fatal("the transport of a hub with a tunnel can take it after a direct failure")
	}
	tr.Detour(hub.Host)
	if _, direct := LocateHub(context.Background(), hub); direct {
		t.Fatal("the next command goes through the tunnel")
	}
	if !strings.Contains(sshConfigOf(t, sshDir), "ProxyCommand") {
		t.Fatal("git follows the tunnel")
	}
}

// A session that outlives the configuration it started with (watch, agent open, devstack connect) takes a tunnel set meanwhile,
// and leaves one that was removed. Another login is not its hub any more.
func TestEdgeTransportFollowsTheConfiguration(t *testing.T) {
	hub, _, _ := tunneledHub(t)
	ctx := context.Background()
	set := func(edit func(*config.Hub)) {
		t.Helper()
		cfg, err := config.Load()
		if err != nil {
			t.Fatal(err)
		}
		if err := cfg.Update(func(c *config.Config) error { edit(&c.Hub); return nil }); err != nil {
			t.Fatal(err)
		}
	}
	none := func(h *config.Hub) { h.TunnelHost, h.TunnelCommand = "", "" }
	set(none)
	plain := hub
	none(&plain)
	s := EdgeTransport(plain)
	if s.Settle(ctx); s.Tunneling() {
		t.Fatal("no tunnel yet")
	}
	set(func(h *config.Hub) { h.TunnelHost, h.TunnelCommand = hub.TunnelHost, hub.TunnelCommand })
	if s.Settle(ctx); !s.Tunneling() || !strings.Contains(strings.Join(s.ConfigArgs(), " "), "ProxyCommand="+hub.TunnelCommand) {
		t.Fatalf("the tunnel set meanwhile is not used: %v", s.ConfigArgs())
	}
	set(none)
	if s.Settle(ctx); s.Tunneling() {
		t.Fatal("the tunnel was removed")
	}
	set(func(h *config.Hub) { h.User, h.TunnelHost, h.TunnelCommand = "bob", hub.TunnelHost, hub.TunnelCommand })
	if s.Settle(ctx); s.Tunneling() {
		t.Fatal("another login's tunnel must not be used")
	}
}

const hubKeyBlob, otherKeyBlob = "AAAAC3NzaC1lZDI1NTE5AAAAIJ7yOY3adbu0KAPWo9Cnl/WVvQUl3/JeGOG/8AT/vIuQ", "AAAAC3NzaC1lZDI1NTE5AAAAIAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"

// On a network where another machine has the hub's address, what goes through the tunnel stays in it: that machine answers, but
// not with the hub's key.
func TestAnotherMachineAtTheHubsAddressDoesNotEndTheTunnel(t *testing.T) {
	hub, sshDir, open := tunneledHub(t)
	name := transport.HostKeyName(hub.Host, hub.Port)
	if err := os.WriteFile(filepath.Join(sshDir, "known_hosts"), []byte(name+" ssh-ed25519 "+hubKeyBlob+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, direct := ProbeHub(context.Background(), hub); direct {
		t.Fatal("nothing answers")
	}
	open()
	blob := otherKeyBlob
	withScanner(t, func(context.Context, string, int) (string, error) { return name + " ssh-ed25519 " + blob, nil })
	if _, direct := ProbeHub(context.Background(), hub); direct || !throughTunnel(hub) {
		t.Fatal("another machine's key: through the tunnel still")
	}
	blob = hubKeyBlob
	if _, direct := ProbeHub(context.Background(), hub); !direct || throughTunnel(hub) {
		t.Fatal("the hub's key: directly again")
	}
}

// 'config set hub.host' while a session is open: the next connection finds the hub on its new address, and only there if it is
// the same hub.
func TestEdgeTransportTriesAnAddressSetMeanwhile(t *testing.T) {
	hub, sshDir, open := tunneledHub(t)
	open() // on 127.0.0.1, the address set below
	before := hub
	before.Host, before.TunnelHost, before.TunnelCommand = "127.0.0.9", "", "" // the hub was here: nothing answers now
	name := func(host string) string { return transport.HostKeyName(host, hub.Port) }
	blob := otherKeyBlob
	withScanner(t, func(_ context.Context, host string, _ int) (string, error) {
		return name(host) + " ssh-ed25519 " + blob, nil
	})
	s := EdgeTransport(before)
	at := func() string { s.Settle(context.Background()); return strings.Join(s.ConfigArgs(), " ") + " " + s.Host }
	if got := at(); !strings.HasSuffix(got, "127.0.0.9") {
		t.Fatalf("without the hub's key it cannot be recognized elsewhere: %s", got)
	}
	if err := os.WriteFile(filepath.Join(sshDir, "known_hosts"), []byte(name("127.0.0.9")+" ssh-ed25519 "+hubKeyBlob+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := at(); !strings.HasSuffix(got, "127.0.0.9") {
		t.Fatalf("another hub's address must not be taken: %s", got)
	}
	blob = hubKeyBlob
	if got := at(); !strings.HasSuffix(got, "127.0.0.1") {
		t.Fatalf("the hub on its new address: %s", got)
	}
}
