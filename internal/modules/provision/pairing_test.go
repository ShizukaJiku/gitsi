package provision

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/fault"
	"github.com/ShizukaJiku/gitsi/internal/machines"
	"github.com/ShizukaJiku/gitsi/internal/module"
	"github.com/ShizukaJiku/gitsi/internal/transport"
)

func TestPairingGuidanceGivesTheExactEdgeCommand(t *testing.T) {
	g := pairingGuidance(edFP, "192.0.2.3", "user", 22)
	for _, want := range []string{"This hub's fingerprint: " + edFP, "gitsi setup edge -host 192.0.2.3 -user user -port 22 -hostkey " + edFP} {
		if !strings.Contains(g, want) {
			t.Errorf("missing %q in:\n%s", want, g)
		}
	}
	// without a readable fingerprint, the command is still valid (without -hostkey)
	g = pairingGuidance("", "10.0.0.2", "u", 2222)
	if !strings.Contains(g, "gitsi setup edge -host 10.0.0.2 -user u -port 2222") || strings.Contains(g, "-hostkey") {
		t.Errorf("%s", g)
	}
}

// edgeEnv prepares an isolated edge; the key is generated with the system's ssh-keygen (as in real use).
func edgeEnv(t *testing.T) (*module.Env, *bytes.Buffer, string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("USERPROFILE", home)
	t.Setenv("HOME", home)
	var out bytes.Buffer
	return &module.Env{Stdin: strings.NewReader(""), Stdout: &out, Stderr: &out, Config: config.Default()}, &out, home
}

func withScanner(t *testing.T, s Scanner) {
	old := hostScanner
	hostScanner = s
	t.Cleanup(func() { hostScanner = old })
}

// A fingerprint that does not match stops BEFORE saving anything: neither configuration nor known_hosts.
func TestSetupEdgeRejectsWrongHostKeyBeforeSavingAnything(t *testing.T) {
	env, _, home := edgeEnv(t)
	line := "127.0.0.1 " + strings.Fields(edPub)[0] + " " + strings.Fields(edPub)[1]
	withScanner(t, scanner(line, nil))

	err := initCmd(context.Background(), env, []string{"-host", "127.0.0.1", "-port", "1", "-user", "u", "-hostkey", rsaFP})
	fe, ok := fault.As(err)
	if !ok || fe.Kind != fault.HostKey {
		t.Fatalf("it should be HostKey: %v", err)
	}
	if _, err := os.Stat(filepath.Join(home, ".gitsi", "config.json")); err == nil {
		t.Error("the configuration must not be saved when the fingerprint does not match")
	}
	if _, err := os.Stat(filepath.Join(home, ".ssh", "known_hosts")); err == nil {
		t.Error("known_hosts must not be written")
	}
	if _, err := os.Stat(filepath.Join(home, ".ssh", "config")); err == nil {
		t.Error("~/.ssh/config must not point the alias to a host that failed the check (#42)")
	}
}

// With -hostkey, a key that cannot be read is a hub that does not answer: categorized, with its action and ssh-keyscan's own
// words, and nothing saved (#42, #43).
func TestSetupEdgeWithHostKeyReportsAnUnreadableKeyAsUnreachable(t *testing.T) {
	for _, cause := range []string{"ssh-keyscan: exit status 1", "ssh-keyscan: exit status 1: connect to host 127.0.0.1 port 1: Connection refused"} {
		env, _, home := edgeEnv(t)
		withScanner(t, scanner("", errors.New(cause)))

		err := initCmd(context.Background(), env, []string{"-host", "127.0.0.1", "-port", "1", "-user", "u", "-hostkey", edFP})
		fe, ok := fault.As(err)
		if !ok || fe.Kind != fault.Unreachable || !strings.Contains(err.Error(), cause) || !strings.Contains(err.Error(), "127.0.0.1:1") || fe.Hint == "" {
			t.Fatalf("%q: %v", cause, err)
		}
		for _, name := range []string{filepath.Join(".ssh", "config"), filepath.Join(".ssh", "known_hosts"), filepath.Join(".ssh", "gitsi_ed25519"), filepath.Join(".gitsi", "config.json")} {
			if _, err := os.Stat(filepath.Join(home, name)); err == nil {
				t.Errorf("%q: %s must not be written", cause, name)
			}
		}
	}
}

// With the right fingerprint it is pinned in known_hosts and it goes on; a network failure is reported with its category (not hidden).
func TestSetupEdgePinsHostKeyAndReportsUnreachableHub(t *testing.T) {
	env, out, home := edgeEnv(t)
	line := "127.0.0.1 " + strings.Fields(edPub)[0] + " " + strings.Fields(edPub)[1]
	withScanner(t, scanner(line, nil))

	err := initCmd(context.Background(), env, []string{"-host", "127.0.0.1", "-port", "1", "-user", "u", "-hostkey", edFP})
	if !strings.Contains(out.String(), "Hub fingerprint verified and pinned: "+edFP) {
		t.Fatalf("output:\n%s", out)
	}
	if b, _ := os.ReadFile(filepath.Join(home, ".ssh", "known_hosts")); !strings.Contains(string(b), line) {
		t.Errorf("known_hosts: %q", b)
	}
	if _, serr := os.Stat(filepath.Join(home, ".gitsi", "config.json")); serr != nil {
		t.Error("with the fingerprint verified the configuration is saved")
	}
	// port 1: nobody listens -> the network failure comes out categorized and with its action, not as a pairing problem
	if fe, ok := fault.As(err); !ok || fe.Kind != fault.Unreachable {
		t.Fatalf("an unreachable hub must be reported as Unreachable, not as 'key not registered': %v\n%s", err, out)
	}
	if strings.Contains(out.String(), "key still has to be registered") {
		t.Errorf("a network failure must not be mistaken for an unregistered key:\n%s", out)
	}
}

// Without -hostkey the fingerprint is shown to compare it, and nothing is pinned.
func TestSetupEdgeWithoutHostKeyOnlyShowsFingerprint(t *testing.T) {
	env, out, home := edgeEnv(t)
	line := "127.0.0.1 " + strings.Fields(edPub)[0] + " " + strings.Fields(edPub)[1]
	withScanner(t, scanner(line, nil))
	// a reserve of another hub: it is told who still gets in
	env.Config.Hub, env.Config.Reserve = config.Hub{Host: "192.0.2.5", User: "ana", Port: 22}, config.Reserve{Host: "192.0.2.1", Port: 22}
	persist(t, env.Config)
	self, err := machines.LocalID()
	reg := machines.Of(env.Config)
	if err = errors.Join(err, reg.KeepCopy(self, func(c *machines.Copy) { c.At, c.Kept = time.Now(), []string{"kept"} })); err != nil {
		t.Fatal(err)
	}
	_ = initCmd(context.Background(), env, []string{"-host", "127.0.0.1", "-port", "1", "-user", "u"})
	if copies, err := reg.Copies(); err != nil || !copies[self].At.IsZero() || len(copies[self].Kept) != 1 {
		t.Errorf("the copy of its previous hub: %+v %v", copies[self], err)
	}
	if !strings.Contains(out.String(), "-reserve -off") {
		t.Errorf("nothing about its previous hub:\n%s", out)
	}
	if !strings.Contains(out.String(), "Hub fingerprint: "+edFP) || !strings.Contains(out.String(), "-hostkey") {
		t.Fatalf("it must show the fingerprint and how to pin it:\n%s", out)
	}
	if _, err := os.Stat(filepath.Join(home, ".ssh", "known_hosts")); err == nil {
		t.Error("without -hostkey nothing is pinned")
	}
}

func TestSetupEdgeContinuesWhenFingerprintCannotBeScannedWithoutAnExpectation(t *testing.T) {
	env, out, home := edgeEnv(t)
	key := filepath.Join(home, ".ssh", "gitsi_ed25519")
	if err := os.MkdirAll(filepath.Dir(key), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(key, []byte("test private key"), 0o600); err != nil {
		t.Fatal(err)
	}
	withScanner(t, scanner("", errors.New("ssh-keyscan unavailable")))

	err := initCmd(context.Background(), env, []string{"-host", "127.0.0.1", "-port", "1", "-user", "u"})
	if fe, ok := fault.As(err); !ok || fe.Kind != fault.Unreachable {
		t.Fatalf("scanner failure without an expected fingerprint should proceed to the connection check: %v", err)
	}
	if _, err := os.Stat(filepath.Join(home, ".gitsi", "config.json")); err != nil {
		t.Fatalf("configuration should be saved after the optional scan fails: %v", err)
	}
	if strings.Contains(out.String(), "Hub fingerprint:") || strings.Contains(out.String(), "key still has to be registered") {
		t.Fatalf("an unavailable scanner must not fabricate a fingerprint or report a pairing failure:\n%s", out)
	}
}

func TestLocalIPToward(t *testing.T) {
	if ip := localIPToward("127.0.0.1", 22); ip != "127.0.0.1" {
		t.Fatalf("%q", ip)
	}
	if ip := localIPToward("host.invalid.local.", 22); !strings.HasPrefix(ip, "<") {
		t.Fatalf("without a route it must leave a placeholder, not invent: %q", ip)
	}
}

// ssh on Windows refuses a config that another account may read: the file must not take what its folder lets in.
func TestSSHConfigDoesNotTakeTheFoldersPermissions(t *testing.T) {
	onlyWindows(t)
	dir := t.TempDir()
	if out, err := exec.Command("icacls", dir, "/grant", "*S-1-1-0:(OI)(CI)F").CombinedOutput(); err != nil { // Everyone
		t.Fatalf("%v: %s", err, out)
	}
	file := filepath.Join(dir, "config")
	check := func() {
		t.Helper()
		out, err := exec.Command("icacls", file).CombinedOutput()
		if err != nil || strings.Contains(string(out), "(I)") {
			t.Errorf("%v: it inherits permissions:\n%s", err, out)
		}
		if _, err := os.ReadFile(file); err != nil {
			t.Errorf("its owner must read it: %v", err)
		}
	}
	if err := writeSSHConfig(dir, &config.Config{Hub: config.Hub{Host: "192.0.2.2", User: "ana"}}); err != nil {
		t.Fatal(err)
	}
	check()
	if err := removeSSHBlock(file); err != nil {
		t.Fatal(err)
	}
	check()
}

// The hub died, and pairing with it again is the first thing its user tries: what is needed to replace it stays.
func TestPairingAgainWithASilentHubForgetsNothing(t *testing.T) {
	for host, kept := range map[string]bool{"192.0.2.5": true, "198.51.100.5": true, "192.0.2.77": false} {
		t.Run(host, func(t *testing.T) {
			env, out, home := edgeEnv(t)
			withScanner(t, scanner("", errors.New("timed out")))
			previous := initConnectionCheck
			t.Cleanup(func() { initConnectionCheck = previous })
			initConnectionCheck = func(context.Context, *transport.SSHExec) (transport.Result, error) {
				return transport.Result{}, errSilent
			}
			self, err := machines.LocalID()
			err = errors.Join(err, env.Config.Update(func(c *config.Config) error {
				c.Hub = config.Hub{Host: "192.0.2.5", User: "owner", KeyFile: writeTestKey(t, home, keyOwn), Addresses: []string{"192.0.2.5", "198.51.100.5"}}
				return nil
			}), machines.Of(env.Config).KeepCopy(self, func(c *machines.Copy) { c.At, c.Term = time.Now(), 2 }))
			_, rerr := machines.KeepReserves([]machines.Machine{pcAt("192.0.2.1")})
			_, merr := machines.KeepMandate(machines.Mandate{Term: 2, Hub: machines.Machine{ID: idOld}})
			if err = errors.Join(err, rerr, merr); err != nil {
				t.Fatal(err)
			}
			_ = initCmd(t.Context(), env, []string{"-host", host, "-user", "owner"})
			copies, cerr := machines.Of(env.Config).Copies()
			reserves, rerr := machines.KnownReserves()
			known, merr := machines.KnownMandate()
			if err := errors.Join(cerr, rerr, merr); err != nil {
				t.Fatal(err)
			}
			c := copies[self]
			if !c.At.IsZero() != kept || (c.Term == 2) != kept || (len(reserves) == 1) != kept || (known.Term == 2) != kept {
				t.Errorf("kept = %v, want %v: %+v %+v %+v\n%s", !kept, kept, c, reserves, known, out)
			}
			if kept && len(env.Config.Hub.Addresses) != 2 {
				t.Errorf("addresses = %v", env.Config.Hub.Addresses)
			}
		})
	}
}
