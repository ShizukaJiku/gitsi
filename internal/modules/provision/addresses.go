package provision

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/transport"
)

// A hub that moves between networks has an address on each (hub.addresses). The edge uses the current one while it answers;
// otherwise it tries the rest and changes to the first that presents the host key known_hosts already has for this hub: an
// address only says where to look, the key says who it is.
//
// The current address is not asked for its key: ssh does, on connecting. It is only when the tunnel is the way now, so another
// machine that has the hub's address on this network does not take the edge out of it.

// How long an address may take to answer: the current one, and the others once it did not.
const (
	currentAddressTimeout = 1500 * time.Millisecond
	otherAddressTimeout   = 3 * time.Second
)

// LocateHub returns the address hub answers on, and saves it when it is another one; direct says it answered. Without an answer
// it returns hub.Host, whose error explains itself, or, with a tunnel, says to go through it (route.go).
func LocateHub(ctx context.Context, hub config.Hub) (host string, direct bool) {
	home, err := os.UserHomeDir()
	if err != nil {
		return hub.Host, true
	}
	sshDir := filepath.Join(home, ".ssh")
	if !hub.Tunneled() { // the current address unless another one answers with its key
		host, _ = locateAnswering(ctx, sshDir, hub, false)
		return host, true
	}
	r := readRoute()
	if r.recent(hub) {
		return hub.Host, false
	}
	return probeHub(ctx, sshDir, hub, r)
}

// locateAnswering asks the current address, then the others; found says one answered (with the hub's key, for the others and,
// with checkCurrent, for the current one too).
func locateAnswering(ctx context.Context, sshDir string, hub config.Hub, checkCurrent bool) (host string, found bool) {
	current := answers(ctx, hub.Host, hub.Port, currentAddressTimeout)
	if current && !checkCurrent {
		return hub.Host, true
	}
	knownHosts := filepath.Join(sshDir, "known_hosts")
	want := hubFingerprint(knownHosts, hub)
	if want == "" {
		return hub.Host, current // no known key to compare: ssh decides
	}
	if current {
		if _, err := VerifyHostKey(ctx, hostScanner, hub.Host, hub.Port, want, knownHosts); err == nil {
			return hub.Host, true
		}
	}
	others := slices.DeleteFunc(slices.Clone(hub.Addresses), func(a string) bool { return a == hub.Host })
	up := make(chan string, len(others))
	for _, a := range others {
		go func() {
			if !answers(ctx, a, hub.Port, otherAddressTimeout) {
				a = ""
			}
			up <- a
		}()
	}
	for range others {
		a := <-up
		if a == "" {
			continue
		}
		if _, err := VerifyHostKey(ctx, hostScanner, a, hub.Port, want, knownHosts); err != nil {
			continue
		}
		saveAddress(sshDir, hub, a)
		return a, true
	}
	return hub.Host, false
}

// saveAddress leaves address as hub's in the configuration and in the ~/.ssh/config block git uses. It is best effort: this
// command already knows where the hub is. Another configured hub is not touched.
func saveAddress(sshDir string, hub config.Hub, address string) {
	cfg, err := config.Load()
	if err != nil {
		return
	}
	changed := false
	err = cfg.Update(func(c *config.Config) error {
		if changed = c.Hub.SameHub(hub); changed {
			c.Hub.Addresses = union(c.Hub.Addresses, c.Hub.Host)
			c.Hub.Host = address
		}
		return nil
	})
	if err == nil && changed {
		_ = writeSSHConfig(sshDir, cfg)
	}
}

func answers(ctx context.Context, host string, port int, wait time.Duration) bool {
	d := net.Dialer{Timeout: wait}
	conn, err := d.DialContext(ctx, "tcp", net.JoinHostPort(host, strconv.Itoa(portOr22(port))))
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}

// knownFingerprint is the fingerprint of the ed25519 key known_hosts has for host, or "".
func knownFingerprint(path, host string, port int) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	host = transport.HostKeyName(host, port)
	for line := range strings.Lines(string(b)) {
		f := strings.Fields(line)
		if len(f) >= 3 && f[1] == "ssh-ed25519" && slices.Contains(strings.Split(f[0], ","), host) {
			if fp, err := Fingerprint(strings.Join(f[:3], " ")); err == nil {
				return fp
			}
		}
	}
	return ""
}

// hubFingerprint is the key known_hosts has for hub, on any of its addresses, or "".
func hubFingerprint(knownHosts string, hub config.Hub) string {
	for _, a := range union([]string{hub.Host}, hub.Addresses...) {
		if fp := knownFingerprint(knownHosts, a, hub.Port); fp != "" {
			return fp
		}
	}
	return ""
}

// leaveHub keeps the addresses of the hub c has, which is about to be another machine.
func leaveHub(c *config.Config) {
	home, err := os.UserHomeDir()
	if err != nil || c.Hub.Host == "" {
		return
	}
	if fp := hubFingerprint(filepath.Join(home, ".ssh", "known_hosts"), c.Hub); fp != "" {
		if c.HubAddresses == nil {
			c.HubAddresses = map[string][]string{}
		}
		c.HubAddresses[fp] = union(c.Hub.Addresses, c.Hub.Host)
	}
}

// changeHub makes hub, whose host key is fingerprint, the hub of c, with the addresses c knew of it.
func changeHub(c *config.Config, hub config.Hub, fingerprint string) {
	leaveHub(c)
	if all := union(c.HubAddresses[fingerprint], hub.Host); len(all) > 1 {
		hub.Addresses = all
	}
	delete(c.HubAddresses, fingerprint)
	c.Hub = hub
}

// usesAddress says whether host is an address of hub, the one it uses now or another it had.
func usesAddress(hub config.Hub, host string) bool {
	return hub.Host == host || slices.Contains(hub.Addresses, host)
}

// sameHub says whether now is the hub before was: same user and port, and the key pinned for before's address is the one now
// presents. When it presents none (fingerprint is ""), because it does not answer, the address decides.
func sameHub(knownHosts string, before, now config.Hub, fingerprint string) bool {
	if before.Host == "" || before.User != now.User || portOr22(before.Port) != portOr22(now.Port) {
		return false
	}
	if fingerprint == "" {
		return usesAddress(before, now.Host)
	}
	return knownFingerprint(knownHosts, before.Host, before.Port) == fingerprint
}

// keepAddresses are the addresses of now, a hub just paired: those of before too when it is the same hub on another network,
// that is, when before's host key is fingerprint.
func keepAddresses(knownHosts string, before, now config.Hub, fingerprint string) []string {
	if !sameHub(knownHosts, before, now, fingerprint) {
		return nil
	}
	if before.Host == now.Host {
		return before.Addresses
	}
	return union(before.Addresses, before.Host, now.Host)
}
