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
	"github.com/ShizukaJiku/gitsi/internal/fault"
	"github.com/ShizukaJiku/gitsi/internal/transport"
)

// Pairing again with the same hub changes only what is given, and git takes the same way as gitsi.
func TestPairingAgainKeepsThePortAndTheKey(t *testing.T) {
	env, out, home := edgeEnv(t)
	withScanner(t, func(_ context.Context, host string, port int) (string, error) {
		return transport.HostKeyName(host, port) + " " + edPub, nil
	})
	var tr *transport.SSHExec
	withLogin(t, &tr)
	key := filepath.Join(home, ".ssh", "own")
	if err := initCmd(t.Context(), env, []string{"-host", "192.0.2.1", "-user", "ana", "-port", "2222", "-key", key, "-hostkey", edFP}); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if err := env.Config.Update(func(c *config.Config) error { c.Hub.PrevKeyFile = key + ".old"; return nil }); err != nil {
		t.Fatal(err)
	}
	if err := initCmd(t.Context(), env, []string{"-host", "192.0.2.1", "-user", "ana"}); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if err := env.Config.Update(func(c *config.Config) error {
		c.Hub.Port, c.Hub.TunnelHost, c.Hub.TunnelCommand = 0, "ssh.example.com", "proxy %h"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := PinKnownHosts(filepath.Join(home, ".ssh", "known_hosts"), "192.0.2.1 "+edPub); err != nil {
		t.Fatal(err)
	}
	if err := initCmd(t.Context(), env, []string{"-host", "192.0.2.1", "-user", "ana", "-port", "22"}); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if h := env.Config.Hub; !h.Tunneled() || h.PrevKeyFile == "" {
		t.Fatalf("no port and port 22 are the same hub: %+v", h)
	}
	if err := initCmd(t.Context(), env, []string{"-host", "192.0.2.1", "-user", "ana", "-port", "2222"}); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if h := env.Config.Hub; h.Port != 2222 || h.KeyFile != key {
		t.Fatalf("%+v", h)
	}
	if b, _ := os.ReadFile(filepath.Join(home, ".ssh", "config")); !strings.Contains(string(b), "Port 2222") {
		t.Fatal(string(b))
	}
}

// Another machine may have the hub's address on this network: with the fingerprint, the tunnel decides.
func TestPairingTriesTheTunnelWhenAnotherMachineHasTheAddress(t *testing.T) {
	for name, key := range map[string]string{"the hub is behind the tunnel": edPub, "nor does the tunnel lead to it": ""} {
		t.Run(name, func(t *testing.T) {
			env, out, home := edgeEnv(t)
			withScanner(t, func(_ context.Context, host string, port int) (string, error) {
				return transport.HostKeyName(host, port) + " ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8g", nil
			})
			var asked []string
			withTunnelScanner(t, key, &asked)
			var tr *transport.SSHExec
			withLogin(t, &tr)
			err := initCmd(t.Context(), env, append(tunnelFlags, "-hostkey", edFP))
			_, saved := os.Stat(filepath.Join(home, ".gitsi", "config.json"))
			if key != "" && !readRoute().recent(env.Config.Hub) {
				t.Fatal("the login would go to the other machine")
			}
			if (err == nil) != (key != "") || (saved == nil) != (key != "") || len(asked) != 1 {
				t.Fatalf("%v, saved %v, asked %v\n%s", err, saved, asked, out)
			}
		})
	}
}

// A hub that has not admitted this machine does not answer it: also without a terminal, what to run there is said.
func TestPairingWithoutATerminalSaysWhatToRunOnTheHub(t *testing.T) {
	env, out, _ := edgeEnv(t)
	withScanner(t, func(context.Context, string, int) (string, error) { return "", errors.New("timeout") })
	old := initConnectionCheck
	initConnectionCheck = func(context.Context, *transport.SSHExec) (transport.Result, error) {
		return transport.Result{}, &fault.Error{Kind: fault.Unreachable, Msg: "timed out"}
	}
	t.Cleanup(func() { initConnectionCheck = old })
	if err := initCmd(t.Context(), env, []string{"-host", "192.0.2.1", "-user", "ana"}); err == nil || !strings.Contains(out.String(), "gitsi setup hub -host 192.0.2.1 -edge ") {
		t.Fatalf("%v\n%s", err, out)
	}
}

func TestAnEarlierHostForEveryoneIsSaid(t *testing.T) {
	if _, err := exec.LookPath("ssh"); err != nil {
		t.Skip("no ssh")
	}
	dir := t.TempDir()
	hub := config.Hub{Host: "192.0.2.1", User: "ana", KeyFile: filepath.Join(dir, "k")}
	for _, c := range []struct{ before, want string }{{"Host *\n  User bob\n", "sets user to bob"}, {"Host * !gitsi-hub\n  User bob\n", ""}, {"", ""}} {
		if err := os.WriteFile(filepath.Join(dir, "config"), []byte(c.before), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := writeSSHConfig(dir, &config.Config{Hub: hub}); err != nil {
			t.Fatal(err)
		}
		if got := aliasOverridden(t.Context(), dir, hub); (got == "") != (c.want == "") || !strings.Contains(got, c.want) {
			t.Errorf("%q: %q", c.before, got)
		}
	}
}

func TestSetupHubRefusesFoldersNoEdgeCouldUse(t *testing.T) {
	h := newTestHub(t)
	for _, home := range []string{"relative", filepath.Join(t.TempDir(), "a[1]")} {
		if err := h.setup("-home", home, "-edge-ip", "192.0.2.8", "-public-key", keyA); err == nil || !strings.Contains(err.Error(), "Nothing was changed") {
			t.Error(home, err)
		}
	}
	h.env.Config.Home = "gitsi-data" // saved with config set
	if err := h.setup("-edge-ip", "192.0.2.8", "-public-key", keyA); err == nil || !strings.Contains(err.Error(), "Nothing was changed") {
		t.Error(err)
	}
	if len(h.sys.scripts) != 0 || h.env.Config.Role == config.RoleHub {
		t.Fatal("the machine was changed", h.sys.scripts)
	}
}

// A machine that stopped being the hub still admits its edges: it can list and remove them.
func TestAFormerHubListsItsEdges(t *testing.T) {
	h := newTestHub(t)
	h.admit(t, "ana@pc", "192.0.2.8", keyA)
	h.env.Config.Role = config.RoleEdge
	if err := h.edges("ls"); err != nil || !strings.Contains(h.out.String(), "ana@pc") {
		t.Fatal(err, h.out)
	}
}

func TestAnotherKeyIsNoticedOnALineWithSeveralNames(t *testing.T) {
	file := filepath.Join(t.TempDir(), "known_hosts")
	if err := os.WriteFile(file, []byte("hub,192.0.2.10 ssh-ed25519 AAAAold\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := PinKnownHosts(file, "192.0.2.10 "+edPub); err == nil {
		t.Fatal("the old key would stay trusted")
	}
}

// An administrator prepares the hub for another account: gitsi's folders and configuration are where that account's sessions look.
func TestSetupHubForAnotherAccountUsesItsProfile(t *testing.T) {
	h := newTestHub(t)
	mine, theirs := os.Getenv("USERPROFILE"), t.TempDir()
	h.sys.profile = theirs
	h.keys = filepath.Join(theirs, ".ssh", "authorized_keys")
	if err := h.setup("-user", "service", "-edge", "ana@pc", "-edge-ip", "192.0.2.8", "-public-key", keyA); err != nil {
		t.Fatalf("%v\n%s", err, h.out)
	}
	if left, _ := filepath.Glob(filepath.Join(mine, ".gitsi", "[^c]*")); len(left) != 0 { // only that it is a hub
		t.Error("the administrator's own profile was used", left)
	}
	if _, err := os.Stat(filepath.Join(theirs, ".gitsi", "config.json")); err != nil {
		t.Error(err)
	}
	if h.sys.files[h.keys] == "" || h.env.Config.Role != config.RoleHub || len(h.env.Config.Edges) != 1 {
		t.Error(h.sys.files, h.env.Config)
	}
	// from the administrator's account again
	t.Setenv("USERPROFILE", mine)
	t.Setenv("HOME", mine)
	t.Setenv("USERNAME", "builder")
	h.env.Config = config.Default()
	if err := h.edges("rm", "ana@pc"); err != nil || h.sys.files[h.keys] != "" {
		t.Fatal(err, h.sys.files[h.keys])
	}
}

func TestSetupHubRefusesAnAccountWithoutAProfile(t *testing.T) {
	h := newTestHub(t)
	if err := h.setup("-user", "nobody", "-edge-ip", "192.0.2.8", "-public-key", keyA); err == nil || !strings.Contains(err.Error(), "Nothing was changed") {
		t.Fatal(err)
	}
	if h.env.Config.Role == config.RoleHub || strings.Contains(h.sys.files[filepath.Join(os.Getenv("ProgramData"), "ssh", "sshd_config")], "nobody") {
		t.Fatal("changed although it was refused")
	}
}

// The edges that 5.3 recorded in the administrator's profile are still found by name, and go with the hub to the account's.
func TestEdgesRecordedByTheAdministratorAreNotLost(t *testing.T) {
	h := newTestHub(t)
	mine := os.Getenv("USERPROFILE")
	h.sys.profile = t.TempDir()
	h.keys = filepath.Join(h.sys.profile, ".ssh", "authorized_keys")
	back := func() {
		t.Setenv("USERPROFILE", mine)
		t.Setenv("HOME", mine)
		t.Setenv("USERNAME", "builder")
	}
	if err := h.setup("-user", "service", "-edge", "ana@pc", "-edge-ip", "192.0.2.8", "-public-key", keyA); err != nil {
		t.Fatal(err, h.out)
	}
	old := h.env.Config
	if err := os.RemoveAll(filepath.Join(h.sys.profile, ".gitsi")); err != nil { // as 5.3 left it
		t.Fatal(err)
	}
	back()
	h.env.Config = config.Default()
	if err := h.env.Config.Update(func(c *config.Config) error { c.Role, c.Edges = old.Role, old.Edges; return nil }); err != nil {
		t.Fatal(err)
	}
	if err := h.edges("ls"); err != nil || !strings.Contains(h.out.String(), "192.0.2.8") {
		t.Fatal(err, h.out)
	}
	fresh := func() {
		t.Helper()
		back()
		c, err := config.Load()
		if err != nil {
			t.Fatal(err)
		}
		h.env.Config = c
	}
	fresh()
	if err := endReserve(t.Context(), h.env, h.sys, false); err == nil || !strings.Contains(err.Error(), "is the hub") || h.sys.files[h.keys] == "" {
		t.Fatal("closed a hub in use", err)
	}
	fresh()
	if err := h.setup("-user", "service", "-edge", "ana@pc", "-edge-ip", "192.0.2.8", "-public-key", keyB); err == nil || !strings.Contains(err.Error(), "another key") {
		t.Fatal("a second key for the same name", err)
	}
	fresh()
	if err := h.setup("-user", "service", "-port", "2222", "-edge", "leo@pc", "-edge-ip", "192.0.2.9", "-public-key", keyB); err == nil || !strings.Contains(err.Error(), "lock them out") {
		t.Fatal("ana@pc was locked out", err)
	}
	fresh()
	if len(h.env.Config.Edges) != 1 {
		t.Fatal("a refused setup moved them", h.env.Config.Edges)
	}
	if err := h.setup("-user", "service", "-edge", "leo@pc", "-edge-ip", "192.0.2.9", "-public-key", keyB); err != nil {
		t.Fatal(err, h.out)
	}
	if len(h.env.Config.Edges) != 2 {
		t.Fatal(h.env.Config.Edges)
	}
	// a machine that is no longer the hub still knows them by name
	if err := h.env.Config.Update(func(c *config.Config) error { c.Role = config.RoleEdge; return nil }); err != nil {
		t.Fatal(err)
	}
	fresh()
	if len(h.env.Config.Edges) != 0 {
		t.Fatal("recorded in both profiles", h.env.Config.Edges)
	}
	if err := h.edges("rm", "ana@pc"); err != nil || strings.Contains(strings.Join(h.sys.admitted, " "), "192.0.2.8") {
		t.Fatal(err, h.sys.admitted)
	}
	fresh()
	if err := h.edges("ls"); err != nil || strings.Contains(h.out.String(), "ana@pc") || !strings.Contains(h.out.String(), "leo@pc") {
		t.Fatal(err, h.out)
	}
}

// What closes a machine to the others finds their keys in the profile of the account they log in as.
func TestClosingAHubOfAnotherAccountFindsItsKeys(t *testing.T) {
	h := newTestHub(t)
	mine := os.Getenv("USERPROFILE")
	h.sys.profile = t.TempDir()
	h.keys = filepath.Join(h.sys.profile, ".ssh", "authorized_keys")
	named := strings.TrimSuffix(keyB, "gitsi") + "leo"
	if err := h.setup("-user", "service", "-edge", "leo@pc", "-edge-ip", "192.0.2.9", "-public-key", named); err != nil {
		t.Fatal(err, h.out)
	}
	if err := h.setup("-user", "service", "-edge", "ana@pc", "-edge-ip", "192.0.2.8", "-public-key", keyA); err != nil {
		t.Fatal(err, h.out)
	}
	theirs := self(h.env)
	back := func() {
		t.Setenv("USERPROFILE", mine)
		t.Setenv("HOME", mine)
		t.Setenv("USERNAME", "builder")
		h.env.Config = config.Default()
	}
	back()
	steps, _ := uninstaller{home: mine, programData: os.Getenv("ProgramData"), sys: h.sys}.hubSteps()
	if !slices.ContainsFunc(steps, func(s step) bool { return strings.Contains(s.what, h.keys) }) {
		t.Error("uninstall leaves the keys", steps)
	}
	if err := endReserve(t.Context(), h.env, h.sys, false); err == nil || !strings.Contains(err.Error(), "is the hub") {
		t.Fatal(err)
	}
	change := func(fn func(c *config.Config)) {
		t.Helper()
		if err := theirs.use(h.env); err != nil {
			t.Fatal(err)
		}
		if err := h.env.Config.Update(func(c *config.Config) error { fn(c); return nil }); err != nil {
			t.Fatal(err)
		}
		back()
	}
	back()
	h.env.Config.Hub.Host = "203.0.113.7" // of before: setup hub saved in both that this is the hub
	h.env.Config.Role = config.RoleHub
	if err := endReserve(t.Context(), h.env, h.sys, false); err == nil || !strings.Contains(err.Error(), "is the hub") || h.sys.files[h.keys] == "" {
		t.Fatal(err)
	}
	h.env.Config.Role, h.env.Config.Hub.Host = config.RoleEdge, "192.0.2.1" // an edge of this same machine
	if err := endReserve(t.Context(), h.env, h.sys, false); err == nil || !strings.Contains(err.Error(), "is the hub") {
		t.Fatal(err)
	}
	h.env.Config.Role, h.env.Config.Hub.Host = config.RoleHub, "203.0.113.7"
	h.sys.profile = "" // the account cannot be found
	if err := endReserve(t.Context(), h.env, h.sys, false); err == nil || !strings.Contains(err.Error(), "is the hub") {
		t.Fatal(err)
	}
	h.sys.profile = filepath.Dir(filepath.Dir(h.keys))
	// the hub moved, and that account became its reserve
	change(func(c *config.Config) { c.Role, c.Reserve.Host = config.RoleEdge, "192.0.2.1" })
	_ = endReserve(t.Context(), h.env, h.sys, false) // no hub to tell it
	if got := strings.TrimSpace(h.sys.files[h.keys]); got != "" {
		t.Error("still log in:", got)
	}
	if err := theirs.use(h.env); err != nil {
		t.Fatal(err)
	}
	if c, err := config.Load(); err != nil || c.Reserve.Host != "" || len(c.Edges) != 0 {
		t.Error("still a reserve", c, err)
	}
	back()
}

func TestSetupHubForAnotherAccountIsRememberedByWhoRanIt(t *testing.T) {
	h := newTestHub(t)
	mine := os.Getenv("USERPROFILE")
	h.sys.profile = t.TempDir()
	h.env.Config.Hub.Host = "203.0.113.7" // it was an edge
	blocked := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocked, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := h.setup("-user", "service", "-home", filepath.Join(blocked, "gitsi"), "-edge", "ana@pc", "-edge-ip", "192.0.2.8", "-public-key", keyA); err == nil {
		t.Fatal("no folder can be made there")
	}
	t.Setenv("USERPROFILE", mine)
	t.Setenv("HOME", mine)
	t.Setenv("USERNAME", "builder")
	if c, err := config.Load(); err != nil || c.Role == config.RoleHub {
		t.Fatal("a hub although it failed", err)
	}
	h.env.Config = config.Default()
	folder := filepath.ToSlash(filepath.Join(t.TempDir(), "gitsi"))
	if err := h.setup("-user", "service", "-home", folder, "-edge", "ana@pc", "-edge-ip", "192.0.2.8", "-public-key", keyA); err != nil {
		t.Fatal(err, h.out)
	}
	t.Setenv("USERPROFILE", mine)
	t.Setenv("HOME", mine)
	if c, err := config.Load(); err != nil || c.Role != config.RoleHub || c.Home != folder || c.ReposDir == "" || len(c.Edges) != 0 {
		t.Fatal(c, err)
	}
}
