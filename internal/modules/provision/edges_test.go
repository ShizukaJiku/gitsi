package provision

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"cmp"
	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/fault"
	"github.com/ShizukaJiku/gitsi/internal/machines"
	"github.com/ShizukaJiku/gitsi/internal/module"
	"github.com/ShizukaJiku/gitsi/internal/transport"
	"github.com/ShizukaJiku/gitsi/internal/winps"
)

const (
	keyA = "ssh-ed25519 AAAAC3NzAAAA gitsi"
	keyB = "ssh-ed25519 AAAAC3NzBBBB gitsi"
)

var remoteAddressRe = regexp.MustCompile(`-RemoteAddress '([^ ]+)'`)

// firewallSystem is a hub whose firewall rule keeps its addresses between commands, listed the way Windows does.
type firewallSystem struct {
	fakeSystem
	admitted []string
	others   string
	port     string // the rule's port; empty: 22
	readErr  error
}

func (f *firewallSystem) PowerShell(ctx context.Context, s string) (string, error) {
	switch s {
	case winps.SSHRuleAddresses:
		return strings.Join(f.admitted, "\r\n"), f.readErr
	case winps.SSHRulePort:
		return cmp.Or(f.port, "22") + "\r\n", nil
	case winps.OtherSSHRules:
		return f.others, nil
	}
	if strings.Contains(s, "Remove-NetFirewallRule") {
		f.admitted = nil
		if m := remoteAddressRe.FindStringSubmatch(s); m != nil {
			f.admitted = strings.Split(m[1], "','")
		}
	}
	return f.fakeSystem.PowerShell(ctx, s)
}

type testHub struct {
	sys  *firewallSystem
	env  *module.Env
	out  *bytes.Buffer
	keys string // where sshd reads the keys
}

func newTestHub(t *testing.T) *testHub {
	t.Helper()
	home := t.TempDir()
	programData := filepath.Join(home, "ProgramData")
	for k, v := range map[string]string{"HOME": home, "USERPROFILE": home, "ProgramData": programData, "SystemRoot": home, "USERNAME": "builder"} {
		t.Setenv(k, v)
	}
	sys := &firewallSystem{fakeSystem: fakeSystem{
		files:     map[string]string{filepath.Join(programData, "ssh", "sshd_config"): stockSSHD},
		adminResp: "False",
	}}
	old := localAddresses
	localAddresses = func() []net.IP { return []net.IP{net.ParseIP("192.0.2.1")} }
	t.Cleanup(func() { localAddresses = old })
	out := &bytes.Buffer{}
	return &testHub{sys: sys, out: out, keys: filepath.Join(home, ".ssh", "authorized_keys"),
		env: &module.Env{Config: config.Default(), Stdin: strings.NewReader(""), Stdout: out, Stderr: out}}
}

func (h *testHub) setup(args ...string) error {
	h.out.Reset()
	return setupHubForOSWith(context.Background(), h.env, append([]string{"-user", "builder"}, args...), "windows", func() bool { return true }, h.sys)
}

func (h *testHub) edges(args ...string) error {
	h.out.Reset()
	return hubEdgesWith(context.Background(), h.env, args, "windows", func() bool { return true }, h.sys)
}

func (h *testHub) admit(t *testing.T, name, ip, key string) {
	t.Helper()
	if err := h.setup("-host", "192.0.2.1", "-edge", name, "-edge-ip", ip, "-public-key", key); err != nil {
		t.Fatalf("%v\n%s", err, h.out)
	}
}

func TestSetupHubAdmitsASecondEdgeWithoutLosingTheFirst(t *testing.T) {
	h := newTestHub(t)
	h.sys.admitted = []string{"198.51.100.0/255.255.255.0", "192.0.2.7"} // a hub set up by an earlier gitsi, which registered nobody
	h.admit(t, "ana@pc", "192.0.2.8", keyA)
	h.admit(t, "ana@laptop", "192.0.2.9,203.0.113.0/24", keyB)
	want := []string{"198.51.100.0/24", "192.0.2.7", "192.0.2.8", "192.0.2.9", "203.0.113.0/24"}
	if !slices.Equal(h.sys.admitted, want) {
		t.Fatalf("admitted = %v, want %v", h.sys.admitted, want)
	}
	if got := h.sys.files[h.keys]; got != keyA+"\n"+keyB+"\n" {
		t.Fatalf("authorized keys = %q", got)
	}
	if !strings.Contains(h.out.String(), "only from "+strings.Join(want, ", ")) {
		t.Errorf("it must say everybody the firewall admits:\n%s", h.out)
	}
	if len(h.env.Config.Edges) != 2 {
		t.Fatalf("edges = %+v", h.env.Config.Edges)
	}
	// the same edge from another network: its entry grows, it is not repeated
	h.admit(t, "ana@pc", "192.0.2.50", keyA)
	if e := h.env.Config.Edges; len(e) != 2 || !slices.Equal(e[0].Addresses, []string{"192.0.2.8", "192.0.2.50"}) {
		t.Fatalf("edges = %+v", e)
	}
}

func TestSetupHubRefusesWithoutChangingAnything(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		prepare    func(*testHub)
		args       []string
	}{
		{"on another machine", "Nothing was changed", nil, []string{"-host", "192.0.2.99", "-edge-ip", "192.0.2.8", "-public-key", keyA}},
		{"firewall that cannot be read", "already admits", func(h *testHub) { h.sys.readErr = errors.New("denied") }, []string{"-edge-ip", "192.0.2.8", "-public-key", keyA}},
		{"name with another key", "setup hub rm ana@pc", func(h *testHub) {
			h.env.Config.Edges = []config.Edge{{Name: "ana@pc", Key: "SHA256:old"}}
		}, []string{"-edge", "ana@pc", "-edge-ip", "192.0.2.8", "-public-key", keyA}},
		{"bad name", "invalid -edge", nil, []string{"-edge", "a b", "-edge-ip", "192.0.2.8", "-public-key", keyA}},
		{"bad second address", "separated by commas", nil, []string{"-edge-ip", "192.0.2.8,999.1.1.1", "-public-key", keyA}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newTestHub(t)
			h.sys.admitted = []string{"192.0.2.7"}
			if tc.prepare != nil {
				tc.prepare(h)
			}
			if err := h.setup(tc.args...); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want %q", err, tc.want)
			}
			if len(h.sys.files) != 1 || len(h.sys.scripts) != 0 || len(h.sys.runs) != 0 || !slices.Equal(h.sys.admitted, []string{"192.0.2.7"}) || h.env.Config.Role == config.RoleHub {
				t.Fatalf("something changed: files %v, scripts %v, admitted %v", keys(h.sys.files), h.sys.scripts, h.sys.admitted)
			}
		})
	}
}

func TestSetupHubWarnsAboutOtherRulesThatOpenThePort(t *testing.T) {
	h := newTestHub(t)
	h.sys.others = "sshd\r\nit's mine\r\n"
	h.admit(t, "ana@pc", "192.0.2.8", keyA)
	for _, want := range []string{"Disable-NetFirewallRule -Name 'sshd'", "Disable-NetFirewallRule -Name 'it''s mine'"} {
		if !strings.Contains(h.out.String(), want) {
			t.Errorf("missing %q:\n%s", want, h.out)
		}
	}
}

func TestSetupHubRemovesOneEdgeAndKeepsTheRest(t *testing.T) {
	h := newTestHub(t)
	h.admit(t, "ana@pc", "192.0.2.8,198.51.100.0/24", keyA)
	h.admit(t, "ana@laptop", "192.0.2.9,198.51.100.0/24", keyB)
	if err := h.edges("rm", "ANA@pc"); err != nil {
		t.Fatal(err)
	}
	if want := []string{"198.51.100.0/24", "192.0.2.9"}; !slices.Equal(h.sys.admitted, want) { // the shared network stays
		t.Fatalf("admitted = %v, want %v", h.sys.admitted, want)
	}
	if got := h.sys.files[h.keys]; got != keyB+"\n" {
		t.Fatalf("authorized keys = %q", got)
	}
	if e := h.env.Config.Edges; len(e) != 1 || e[0].Name != "ana@laptop" {
		t.Fatalf("edges = %+v", e)
	}
	if err := h.edges("rm", "ana@laptop"); err != nil {
		t.Fatal(err)
	}
	if len(h.sys.admitted) != 0 || !strings.Contains(h.out.String(), "admits no machine") {
		t.Fatalf("admitted = %v\n%s", h.sys.admitted, h.out)
	}
	if err := h.edges("rm", "ana@laptop"); err == nil || !strings.Contains(err.Error(), "setup hub ls") {
		t.Fatalf("an unknown edge: %v", err)
	}
}

func TestSetupHubListsAndRemovesKeysWithoutAName(t *testing.T) {
	h := newTestHub(t)
	h.env.Config.Role = config.RoleHub
	h.sys.admitted = []string{"192.0.2.7"}
	h.sys.files[h.keys] = keyA + "\r\n" + keyB + "\r\n"
	h.env.JSON = true
	if err := h.edges("ls"); err != nil {
		t.Fatal(err)
	}
	var rows []edgeRow
	if err := json.Unmarshal(h.out.Bytes(), &rows); err != nil || len(rows) != 2 || rows[0].Name != "gitsi" {
		t.Fatalf("%v\n%s", err, h.out)
	}
	if err := h.edges("rm", "gitsi"); err == nil || !strings.Contains(err.Error(), "fingerprint") {
		t.Fatalf("two keys with the same name must not be guessed: %v", err)
	}
	if err := h.edges("rm", rows[0].Key); err != nil {
		t.Fatal(err)
	}
	if got := h.sys.files[h.keys]; got != keyB+"\r\n" || !slices.Equal(h.sys.admitted, []string{"192.0.2.7"}) {
		t.Fatalf("keys = %q, admitted = %v", got, h.sys.admitted)
	}
	if !strings.Contains(h.out.String(), "still admits: 192.0.2.7") {
		t.Errorf("it must say what it could not remove:\n%s", h.out)
	}
}

// An edge paired by an earlier gitsi has no name, and nobody knows its address: removing another one must not lock it out.
func TestRemovingAnEdgeKeepsTheAddressAnUnnamedOneMayUse(t *testing.T) {
	h := newTestHub(t)
	h.sys.admitted = []string{"192.0.2.8"}
	h.sys.files[h.keys] = keyB + "\n"
	h.admit(t, "ana@pc", "192.0.2.8", keyA)
	if err := h.edges("rm", "ana@pc"); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(h.sys.admitted, []string{"192.0.2.8"}) || h.sys.files[h.keys] != keyB+"\n" || !strings.Contains(h.out.String(), "still admits 192.0.2.8") {
		t.Fatalf("admitted = %v, keys = %q\n%s", h.sys.admitted, h.sys.files[h.keys], h.out)
	}
}

// An edge that changed its key keeps logging in with the new one: removing the old entry must not say it lost access.
func TestSetupHubSaysWhenTheRemovedKeyWasNotThere(t *testing.T) {
	h := newTestHub(t)
	h.admit(t, "ana@pc", "192.0.2.8", keyA)
	h.sys.files[h.keys] = keyB + "\n"
	if err := h.edges("ls"); err != nil || !strings.Contains(h.out.String(), "no longer authorized") {
		t.Fatalf("%v\n%s", err, h.out)
	}
	reg := machines.Of(h.env.Config) // that machine goes on with another key
	if err := reg.See(machines.Machine{ID: strings.Repeat("a", 32), Name: "ana@pc"}); err != nil {
		t.Fatal(err)
	}
	if err := h.edges("rm", "ana@pc"); err != nil {
		t.Fatal(err)
	}
	if list, err := reg.List(); err != nil || len(list) != 1 {
		t.Errorf("the register forgot it: %v %v", list, err)
	}
	if h.sys.files[h.keys] != keyB+"\n" || strings.Contains(h.out.String(), "no longer logs in") || !strings.Contains(h.out.String(), "by its fingerprint") {
		t.Fatalf("%s", h.out)
	}
}

func withInteractive(t *testing.T, on bool) {
	t.Helper()
	old, wait, poll := interactive, pairingWait, pairingPoll
	interactive = func(*module.Env) bool { return on }
	pairingWait, pairingPoll = 5*time.Second, time.Millisecond
	t.Cleanup(func() { interactive, pairingWait, pairingPoll = old, wait, poll })
}

// A script runs setup edge with an empty input and reads its output: it must get the answer, not a wait.
func TestAnEmptyInputIsNotInteractive(t *testing.T) {
	null, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer null.Close()
	if interactive(&module.Env{Stdin: null, Stdout: &bytes.Buffer{}}) {
		t.Fatal("it would wait for the hub with nobody in front")
	}
}

func TestSetupEdgeWaitsUntilTheHubAdmitsIt(t *testing.T) {
	env, out, _ := edgeEnv(t)
	withInteractive(t, true)
	tries := 0
	// the scan fails while the firewall ignores this machine, and works once it is admitted
	withScanner(t, func(context.Context, string, int) (string, error) {
		if tries < 3 {
			return "", errors.New("timeout")
		}
		return "hub.example " + edPub, nil
	})
	previous := initConnectionCheck
	t.Cleanup(func() { initConnectionCheck = previous })
	initConnectionCheck = func(_ context.Context, tr *transport.SSHExec) (transport.Result, error) {
		tries++
		switch tries {
		case 1:
			return transport.Result{}, fault.New(fault.Unreachable, "no answer", "")
		case 2:
			return transport.Result{}, fault.New(fault.Auth, "rejected", "")
		}
		tr.Binary = filepath.Join(t.TempDir(), "no-ssh") // what follows must not reach a real ssh
		return transport.Result{Stdout: "gitsi-ok"}, nil
	}
	if err := initCmd(context.Background(), env, []string{"-host", "192.0.2.1", "-user", "ana", "-port", "2222"}); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	for _, want := range []string{"does not answer", "gitsi setup hub -host 192.0.2.1 -edge ", " -port 2222", "Waiting for the hub", "Connection to the hub: OK", "Hub fingerprint: " + edFP} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("missing %q:\n%s", want, out)
		}
	}
	if strings.Count(out.String(), "gitsi setup hub -host") != 1 {
		t.Errorf("the command must be printed once:\n%s", out)
	}
	// the address does not say which machine is there: each pairing is another one
	first := env.Config.Hub.Pairing
	if err := initCmd(context.Background(), env, []string{"-host", "192.0.2.1", "-user", "ana", "-port", "2222"}); err != nil || first == "" || env.Config.Hub.Pairing == first {
		t.Errorf("%v: pairing %q after %q", err, env.Config.Hub.Pairing, first)
	}
}

func TestSetupEdgeSaysHowToGoOnWhenTheWaitIsCancelled(t *testing.T) {
	env, _, _ := edgeEnv(t)
	withInteractive(t, true)
	pairingPoll = time.Minute
	withScanner(t, scanner("", errors.New("timeout")))
	ctx, cancel := context.WithCancel(context.Background())
	previous := initConnectionCheck
	t.Cleanup(func() { initConnectionCheck = previous })
	initConnectionCheck = func(context.Context, *transport.SSHExec) (transport.Result, error) {
		cancel()
		return transport.Result{}, fault.New(fault.Auth, "rejected", "")
	}
	err := initCmd(ctx, env, []string{"-host", "192.0.2.1", "-user", "ana"})
	if !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "run the same command again") {
		t.Fatalf("%v", err)
	}
}

func TestSetupEdgeStopsWaitingOnAnotherCause(t *testing.T) {
	env, _, _ := edgeEnv(t)
	withInteractive(t, true)
	withScanner(t, scanner("", errors.New("timeout")))
	previous := initConnectionCheck
	t.Cleanup(func() { initConnectionCheck = previous })
	tries := 0
	initConnectionCheck = func(context.Context, *transport.SSHExec) (transport.Result, error) {
		if tries++; tries == 1 {
			return transport.Result{}, fault.New(fault.Auth, "rejected", "")
		}
		return transport.Result{}, fault.New(fault.HostKey, "another machine", "stop")
	}
	err := initCmd(context.Background(), env, []string{"-host", "192.0.2.1", "-user", "ana"})
	if fe, ok := fault.As(err); !ok || fe.Kind != fault.HostKey || tries != 2 {
		t.Fatalf("after %d tries: %v", tries, err)
	}
}

func TestSetupEdgeProtectsAHub(t *testing.T) {
	old := localAddresses
	localAddresses = func() []net.IP { return []net.IP{net.ParseIP("192.0.2.1")} }
	t.Cleanup(func() { localAddresses = old })

	env, _, home := edgeEnv(t)
	if err := initCmd(context.Background(), env, []string{"-host", "192.0.2.1", "-user", "ana"}); err == nil || !strings.Contains(err.Error(), "is this machine") {
		t.Fatalf("its own address: %v", err)
	}
	env.Config.Role = config.RoleHub
	if err := initCmd(context.Background(), env, []string{"-host", "192.0.2.2", "-user", "ana"}); err == nil || !strings.Contains(err.Error(), "cancelled") {
		t.Fatalf("a hub must not become an edge without asking: %v", err)
	}
	if exists(filepath.Join(home, ".ssh")) || env.Config.Role != config.RoleHub {
		t.Fatal("something changed")
	}
}

// The administrator who runs setup hub need not be the user it admits: ls and rm look at the keys of the admitted one.
func TestSetupHubEdgesOfAnotherUser(t *testing.T) {
	h := newTestHub(t)
	h.sys.profile = t.TempDir()
	if err := h.setup("-user", "user2", "-host", "192.0.2.1", "-edge", "ana@pc", "-edge-ip", "192.0.2.8", "-public-key", keyA); err != nil {
		t.Fatalf("%v\n%s", err, h.out)
	}
	keys := filepath.Join(h.sys.profile, ".ssh", "authorized_keys")
	if h.sys.files[keys] != keyA+"\n" {
		t.Fatalf("files = %v", h.sys.files)
	}
	if err := h.edges("ls"); err != nil || strings.Contains(h.out.String(), "no longer authorized") || !strings.Contains(h.out.String(), "ana@pc") {
		t.Fatalf("%v\n%s", err, h.out)
	}
	if err := h.edges("rm", "ana@pc"); err != nil {
		t.Fatal(err)
	}
	if got := h.sys.files[keys]; strings.Contains(got, "AAAAC3NzAAAA") {
		t.Fatalf("the removed edge still logs in: %q\n%s", got, h.out)
	}
}

// What sshd_config says goes into a script: a value setup hub would not write is not used.
func TestAdmittedUserIgnoresWhatSetupHubDoesNotWrite(t *testing.T) {
	t.Setenv("USERNAME", "builder")
	for config, want := range map[string]string{
		"AllowUsers user2\r\n":           "user2",
		"":                               "builder",
		"#AllowUsers user2":              "builder",
		"AllowUsers user2 user3":         "builder",
		"AllowUsers a';calc;'":           "builder",
		"Match User x\nAllowUsers user2": "builder",
	} {
		sys := &fakeSystem{files: map[string]string{filepath.Join("pd", "ssh", "sshd_config"): config}}
		if got, err := admittedUser(sys, "pd"); err != nil || got != want {
			t.Errorf("%q: %q, %v; want %q", config, got, err, want)
		}
	}
}

// Rewriting the keys file leaves it with its folder's permissions: rm restricts it again, exactly as setup hub.
func TestRemovingAnEdgeKeepsTheKeysFileRestricted(t *testing.T) {
	icacls := func(runs []string) (list []string) {
		for _, r := range runs {
			if strings.HasPrefix(r, "icacls ") {
				list = append(list, r)
			}
		}
		return list
	}
	for _, admin := range []string{"False", "True"} {
		h := newTestHub(t)
		h.sys.adminResp = admin
		h.admit(t, "ana@pc", "192.0.2.8", keyA)
		want := icacls(h.sys.runs)
		h.sys.runs = nil
		if err := h.edges("rm", "ana@pc"); err != nil {
			t.Fatal(err)
		}
		if got := icacls(h.sys.runs); len(want) != 1 || !slices.Equal(got, want) {
			t.Errorf("administrator %s: rm ran %q, setup hub %q", admin, got, want)
		}
	}
}

type icaclsFails struct{ *firewallSystem }

func (icaclsFails) Run(context.Context, string, ...string) (string, error) {
	return "", errors.New("access denied")
}

// The edge is removed whole even when the file cannot be restricted, and the user learns it.
func TestRemovingAnEdgeReportsAnUnrestrictedKeysFile(t *testing.T) {
	h := newTestHub(t)
	h.admit(t, "ana@pc", "192.0.2.8", keyA)
	h.out.Reset()
	err := hubEdgesWith(t.Context(), h.env, []string{"rm", "ana@pc"}, "windows", func() bool { return true }, icaclsFails{h.sys})
	if err == nil || !strings.Contains(err.Error(), "permissions of") {
		t.Fatalf("%v", err)
	}
	if len(h.env.Config.Edges) != 0 || len(h.sys.admitted) != 0 || strings.Contains(h.sys.files[h.keys], "AAAAC3NzAAAA") {
		t.Fatalf("the edge was left half removed: %+v %v", h.env.Config.Edges, h.sys.admitted)
	}
}

// With the real writer and permissions, over a temporary folder that other users may read.
func TestKeysFileDoesNotInheritItsFoldersPermissions(t *testing.T) {
	onlyWindows(t)
	dir := t.TempDir()
	if out, err := exec.Command("icacls", dir, "/grant", "*S-1-5-11:(OI)(CI)RX").CombinedOutput(); err != nil {
		t.Skipf("%v %s", err, out)
	}
	sys, file := realSystem{out: io.Discard}, filepath.Join(dir, "authorized_keys")
	for range 2 { // the second write replaces the restricted file
		if err := sys.WriteFile(file, []byte(keyA+"\n")); err != nil {
			t.Fatal(err)
		}
		if err := restrictKeys(t.Context(), sys, file, os.Getenv("USERNAME"), false); err != nil {
			t.Fatal(err)
		}
		if out, err := exec.Command("icacls", file).CombinedOutput(); err != nil || strings.Contains(string(out), "(I)") {
			t.Fatalf("%v: inherited permissions\n%s", err, out)
		}
	}
}

// An edge that reaches the hub over IPv6 is admitted by that address, however it is written: Windows lists the short form.
func TestSetupHubAdmitsAnIPv6Edge(t *testing.T) {
	h := newTestHub(t)
	h.admit(t, "ana@pc", "2001:DB8:0::9,2001:db8:1::/64", keyA)
	if got := strings.Join(h.sys.admitted, " "); got != "2001:db8::9 2001:db8:1::/64" {
		t.Fatalf("admitted: %s", got)
	}
	if err := h.edges("rm", "ana@pc"); err != nil || len(h.sys.admitted) != 0 {
		t.Fatalf("%v, still admitted: %v", err, h.sys.admitted)
	}
	for _, bad := range []string{"fe80::1%eth0", "fe80::1%'; calc; '", "2001:db8::/129", "::ffff:192.0.2.8"} {
		if validEdgeAddr(bad) {
			t.Errorf("%s was accepted", bad)
		}
	}
}

// A machine admitted again with another key is still the same one when its old key goes, also under the name it has now.
func TestRemovingAnOldKeyKeepsTheMachineRegistered(t *testing.T) {
	h := newTestHub(t)
	h.admit(t, "ana@pc", "192.0.2.8", keyA)
	h.admit(t, "a.perez@pc", "192.0.2.8", keyB)
	if err := h.env.Config.Update(func(c *config.Config) error { c.Home = filepath.ToSlash(t.TempDir()); return nil }); err != nil {
		t.Fatal(err)
	}
	reg, id := machines.Of(h.env.Config), strings.Repeat("a", 32)
	how := machines.Reserve{Reserve: config.Reserve{Host: "192.0.2.8", Port: 22}, User: "ana", HostKey: edFP}
	err := errors.Join(reg.See(machines.Machine{ID: id, Name: "ana@pc"}), reg.SetReserve(machines.Machine{ID: id, Name: "a.perez@pc"}, how))
	if _, rerr := reg.Rename("a.perez@pc", "corp"); err != nil || rerr != nil {
		t.Fatal(err, rerr)
	}
	old, _ := Fingerprint(keyA)
	if err := h.edges("rm", old); err != nil {
		t.Fatal(err)
	}
	if list, err := reg.List(); err != nil || len(list) != 1 || list[0].Alias != "corp" || list[0].Reserve != how {
		t.Fatalf("registered: %+v %v", list, err)
	}
	if err := h.edges("rm", "corp"); err != nil {
		t.Fatal(err)
	}
	if list, err := reg.List(); err != nil || len(list) != 0 {
		t.Fatalf("its last key went, and it is still registered: %+v %v", list, err)
	}
}

// An edge is removed by its alias, also when Windows gave its user another name after it was admitted, and its alias is free again.
func TestSetupHubRemovesAnEdgeByItsAlias(t *testing.T) {
	h := newTestHub(t)
	h.admit(t, "ana@pc", "192.0.2.8", keyA)
	h.admit(t, "ana@laptop", "192.0.2.9", keyB)
	h.env.Config.Home = t.TempDir()
	reg := machines.Of(h.env.Config)
	for _, name := range []string{"ana@pc", "a.perez@pc"} {
		if err := reg.See(machines.Machine{ID: strings.Repeat("a", 32), Name: name}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := reg.Rename("a.perez@pc", "corp"); err != nil {
		t.Fatal(err)
	}
	if err := h.edges("rm", "corp"); err != nil {
		t.Fatal(err)
	}
	if got := h.sys.files[h.keys]; got != keyB+"\n" {
		t.Fatalf("authorized keys = %q", got)
	}
	if list, err := reg.List(); err != nil || len(list) != 0 {
		t.Fatalf("it is still registered: %+v %v", list, err)
	}
}

// A reserve removed after it changed its key gets no more copies of the hub, although nobody knows which key it uses now.
func TestARemovedReserveGetsNoMoreCopies(t *testing.T) {
	h := newTestHub(t)
	h.admit(t, "ana@pc", "192.0.2.8", keyA)
	h.sys.files[h.keys] = keyB + "\n"
	reg, m := machines.Of(h.env.Config), machines.Machine{ID: strings.Repeat("a", 32), Name: "ana@pc"}
	if err := reg.SetReserve(m, machines.Reserve{Reserve: config.Reserve{Host: "192.0.2.8", Port: 22}, User: "ana", HostKey: edFP}); err != nil {
		t.Fatal(err)
	}
	if err := h.edges("rm", "ana@pc"); err != nil {
		t.Fatal(err)
	}
	if list, err := reg.List(); err != nil || len(list) != 1 || list[0].Reserve != (machines.Reserve{}) {
		t.Errorf("registered: %+v %v", list, err)
	}
	if !strings.Contains(h.out.String(), "gets no more copies") {
		t.Errorf("output:\n%s", h.out)
	}
}

// Removed while the register cannot be written, a reserve would go on receiving copies: that is an error, and the command can be repeated.
func TestARemovedReserveIsTakenOutOfTheRegisterOnRetry(t *testing.T) {
	for name, key := range map[string]string{"with its key": keyA, "with another key": keyB} {
		t.Run(name, func(t *testing.T) {
			h := newTestHub(t)
			h.admit(t, "ana@pc", "192.0.2.8", keyA)
			h.sys.files[h.keys] = key + "\n"
			reg, m := machines.Of(h.env.Config), machines.Machine{ID: strings.Repeat("a", 32), Name: "ana@pc"}
			if err := reg.SetReserve(m, machines.Reserve{Reserve: config.Reserve{Host: "192.0.2.8", Port: 22}, User: "ana", HostKey: edFP}); err != nil {
				t.Fatal(err)
			}
			file := filepath.Join(reg.Dir, "machines.json")
			good, err := os.ReadFile(file)
			if err = errors.Join(err, os.WriteFile(file, []byte("{"), 0o600)); err != nil {
				t.Fatal(err)
			}
			if err := h.edges("rm", "ana@pc"); err == nil || !strings.Contains(err.Error(), "run this again") {
				t.Fatalf("%v\n%s", err, h.out)
			}
			if strings.Contains(h.sys.files[h.keys], keyA) {
				t.Error("its key still logs in")
			}
			if err := os.WriteFile(file, good, 0o600); err != nil {
				t.Fatal(err)
			}
			if err := h.edges("rm", "ana@pc"); err != nil {
				t.Fatalf("again: %v\n%s", err, h.out)
			}
			if left, err := reg.Reserves(""); err != nil || len(left) != 0 {
				t.Errorf("it still gets copies: %+v %v", left, err)
			}
		})
	}
}

// Admitting one more edge changes neither the port nor the user the others log in with.
func TestAdmittingAnEdgeKeepsWhereTheOthersEnter(t *testing.T) {
	h := newTestHub(t)
	h.sys.profile = t.TempDir()
	if err := h.setup("-port", "2222", "-edge", "ana@pc", "-edge-ip", "192.0.2.8", "-public-key", keyA); err != nil {
		t.Fatal(err)
	}
	h.sys.scripts = nil
	h.admit(t, "ana@laptop", "192.0.2.9", keyB)
	path := filepath.Join(os.Getenv("ProgramData"), "ssh", "sshd_config")
	if port, user := managedLogin(h.sys.files[path]); port != 2222 || user != "builder" || !strings.Contains(strings.Join(h.sys.scripts, "\n"), "-LocalPort 2222 ") {
		t.Fatal(port, user, h.sys.scripts)
	}
	h.env.Config.Role = config.RoleEdge // a former hub: its edges still log in
	h.admit(t, "ana@third", "192.0.2.11", keyB)
	if port, _ := managedLogin(h.sys.files[path]); port != 2222 {
		t.Fatal(port)
	}
	before, me := h.sys.files[path], self(h.env)
	if err := h.setup("-user", "other", "-edge", "ana@tablet", "-edge-ip", "192.0.2.10", "-public-key", keyB); err == nil || !strings.Contains(err.Error(), "builder") {
		t.Fatal(err)
	}
	if err := me.use(h.env); err != nil { // the next command is another process
		t.Fatal(err)
	}
	h.env.Config.Edges = nil // a hub prepared by gitsi 4: the keys are there, registered by nobody
	if err := h.setup("-port", "22", "-edge", "ana@tablet", "-edge-ip", "192.0.2.10", "-public-key", keyB); err == nil || !strings.Contains(err.Error(), "-port 2222") {
		t.Fatal(err)
	}
	if err := h.edges("ls"); err != nil || strings.Count(h.out.String(), "SHA256:") != 2 { // what the refusal says to run works there
		t.Fatal(err, h.out)
	}
	if h.sys.files[path] != before {
		t.Fatal("changed although it was refused")
	}
	h.sys.files[path] = strings.Replace(before, "AllowUsers builder", "AllowUsers builder ana", 1)
	h.env.Config.Edges = []config.Edge{{Name: "ana@pc", Key: "SHA256:x"}}
	if err := h.setup("-port", "22", "-edge-ip", "192.0.2.10", "-public-key", keyB); err == nil || !strings.Contains(err.Error(), "-port 2222") {
		t.Fatal(err)
	}

}

func TestHardenSSHDReadsKeywordsInAnyCase(t *testing.T) {
	got := strings.Join(HardenSSHD([]string{"allowusers bob", "port 2200", "match User ci", "  passwordauthentication yes"}, "ana", 22), "\n")
	if strings.Contains(got, "bob") || strings.Contains(got, "2200") || !strings.Contains(got, "match User ci\n  passwordauthentication yes") {
		t.Fatal(got)
	}
}
