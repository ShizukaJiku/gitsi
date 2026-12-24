package provision

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/config"
)

// movedHub is an edge whose hub no longer answers on 192.0.2.1 but does on 127.0.0.1; presented is the host key shown there.
func movedHub(t *testing.T, presented string) (hub config.Hub, sshDir string) {
	t.Helper()
	env, _, home := edgeEnv(t)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	_, port, _ := net.SplitHostPort(l.Addr().String())
	hub = config.Hub{Host: "192.0.2.1", User: "ana", Port: l.Addr().(*net.TCPAddr).Port, Alias: "gitsi-hub", Addresses: []string{"192.0.2.1", "127.0.0.1"}}
	if err := env.Config.Update(func(c *config.Config) error { c.Hub = hub; return nil }); err != nil {
		t.Fatal(err)
	}
	sshDir = filepath.Join(home, ".ssh")
	if err := os.MkdirAll(sshDir, 0o700); err != nil {
		t.Fatal(err)
	}
	key := strings.Join(strings.Fields(edPub)[:2], " ")
	if err := os.WriteFile(filepath.Join(sshDir, "known_hosts"), []byte("[192.0.2.1]:"+port+" "+key+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	withScanner(t, scanner("[127.0.0.1]:"+port+" "+presented, nil))
	return hub, sshDir
}

func TestLocateHubFollowsTheSameHubToAnotherAddress(t *testing.T) {
	hub, sshDir := movedHub(t, strings.Join(strings.Fields(edPub)[:2], " "))
	if got, _ := LocateHub(context.Background(), hub); got != "127.0.0.1" {
		t.Fatalf("address: %s", got)
	}
	saved, err := config.Load()
	if err != nil || saved.Hub.Host != "127.0.0.1" || !slices.Equal(saved.Hub.Addresses, hub.Addresses) {
		t.Errorf("configuration: %+v, %v", saved.Hub, err)
	}
	if b, _ := os.ReadFile(filepath.Join(sshDir, "config")); !strings.Contains(string(b), "127.0.0.1") {
		t.Errorf("git would still use the old address: %s", b)
	}
	if knownFingerprint(filepath.Join(sshDir, "known_hosts"), "127.0.0.1", hub.Port) == "" {
		t.Error("the key was not pinned for the new address")
	}
}

// A machine that answers on one of the addresses with another key is not the hub.
func TestLocateHubIgnoresAnotherMachine(t *testing.T) {
	other := "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
	hub, sshDir := movedHub(t, other)
	if got, _ := LocateHub(context.Background(), hub); got != hub.Host {
		t.Fatalf("address: %s", got)
	}
	if saved, err := config.Load(); err != nil || saved.Hub.Host != hub.Host || exists(filepath.Join(sshDir, "config")) {
		t.Errorf("something was saved: %+v, %v", saved.Hub, err)
	}
	// without a known key there is nothing to compare with
	if err := os.Remove(filepath.Join(sshDir, "known_hosts")); err != nil {
		t.Fatal(err)
	}
	if got, _ := LocateHub(context.Background(), hub); got != hub.Host {
		t.Errorf("without a known key: %s", got)
	}
}

// Pairing again from another network keeps both addresses; pairing with another hub forgets the earlier one's.
func TestSetupEdgeKeepsTheAddressesOfTheSameHub(t *testing.T) {
	hub, sshDir := movedHub(t, edPub)
	known := filepath.Join(sshDir, "known_hosts")
	before := hub
	before.Addresses = nil
	now := config.Hub{Host: "127.0.0.1", User: "ana", Port: hub.Port}
	fp := knownFingerprint(known, hub.Host, hub.Port)
	if got := keepAddresses(known, before, now, fp); !slices.Equal(got, []string{"192.0.2.1", "127.0.0.1"}) {
		t.Errorf("same hub: %v", got)
	}
	if got := keepAddresses(known, before, now, "SHA256:other"); got != nil {
		t.Errorf("another hub: %v", got)
	}
}

func TestConfigSetHubAddresses(t *testing.T) {
	env, _, _ := edgeEnv(t)
	if err := setSetting(env, "hub.host", "192.0.2.9"); err != nil || env.Config.Hub.Pairing == "" {
		t.Errorf("another hub set by hand is another pairing: %+v, %v", env.Config.Hub, err)
	}
	paired := env.Config.Hub.Pairing
	defer func() {
		env.Config.Hub.Addresses = nil
		if err := errors.Join(setSetting(env, "hub.addresses", "192.0.2.9,192.0.2.10"), setSetting(env, "hub.host", "192.0.2.10")); err != nil {
			t.Error(err)
		}
		if env.Config.Hub.Pairing != paired {
			t.Error("its addresses are not another hub")
		}
	}()
	if err := setSetting(env, "hub.addresses", "192.0.2.1, 192.0.2.2,192.0.2.1"); err != nil || !slices.Equal(env.Config.Hub.Addresses, []string{"192.0.2.1", "192.0.2.2"}) {
		t.Errorf("%v, %v", env.Config.Hub.Addresses, err)
	}
	if err := setSetting(env, "hub.addresses", "-oProxyCommand=x"); err == nil {
		t.Error("an ssh option is not an address")
	}
	if err := setSetting(env, "hub.addresses", ""); err != nil || env.Config.Hub.Addresses != nil {
		t.Errorf("empty must clear it: %v, %v", env.Config.Hub.Addresses, err)
	}
}
