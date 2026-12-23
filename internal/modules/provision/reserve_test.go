package provision

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/hubop"
	"github.com/ShizukaJiku/gitsi/internal/layout"
	"github.com/ShizukaJiku/gitsi/internal/machines"
	"github.com/ShizukaJiku/gitsi/internal/module"
	"github.com/ShizukaJiku/gitsi/internal/transport"
)

const (
	keyHub = "ssh-ed25519 AAAAC3NzHHHH gitsi"
	keyOwn = "ssh-ed25519 AAAAC3NzOOOO gitsi"
	keyOld = "ssh-ed25519 AAAAC3NzDDDD gitsi"
)

// reserveTest is an edge that becomes a reserve and its hub, which runs the real operations on its own home and fake system.
type reserveTest struct {
	published []string // where gitsi was left
	*testHub           // the edge
	transport.Transport
	t       *testing.T
	hub     *firewallSystem
	hubEnv  *module.Env
	hubHome string
	hubKeys string
	logins  []string // what the hub logged in to
}

func (r *reserveTest) Call(ctx context.Context, _ string, in io.Reader, out, stderr io.Writer) (int, error) {
	hub := map[string]string{"HOME": r.hubHome, "USERPROFILE": r.hubHome, "USERNAME": "owner", "ProgramData": filepath.Join(r.hubHome, "ProgramData")}
	saved := map[string]string{}
	for k, v := range hub {
		saved[k] = os.Getenv(k)
		os.Setenv(k, v)
	}
	defer func() {
		for k, v := range saved {
			os.Setenv(k, v)
		}
	}()
	return 0, hubop.Serve(ctx, in, out, stderr, module.HubLookup(r.hubEnv, module.IndexHubOps(mod{}.HubOps())))
}

func writeTestKey(t *testing.T, home, pub string) string {
	t.Helper()
	key := filepath.Join(home, ".ssh", "gitsi_ed25519")
	if err := errors.Join(os.MkdirAll(filepath.Dir(key), 0o700), os.WriteFile(key, []byte("private"), 0o600), os.WriteFile(key+".pub", []byte(pub+"\n"), 0o600)); err != nil {
		t.Fatal(err)
	}
	return key
}

func newReserveTest(t *testing.T) *reserveTest {
	t.Helper()
	r := &reserveTest{testHub: newTestHub(t), t: t, hubHome: t.TempDir()}
	home := os.Getenv("HOME")
	r.sys.files[filepath.Join(os.Getenv("ProgramData"), "ssh", "ssh_host_ed25519_key.pub")] = edPub

	writeTestKey(t, r.hubHome, keyHub)
	r.hubKeys = filepath.Join(r.hubHome, ".ssh", "authorized_keys")
	r.hub = &firewallSystem{admitted: []string{"192.0.2.1", "192.0.2.8", "198.51.100.0/255.255.255.0"}, fakeSystem: fakeSystem{adminResp: "False", files: map[string]string{
		r.hubKeys: strings.Join([]string{keyOwn, keyA, keyB, `from="192.0.2.9" ssh-ed25519 AAAAC3NzFFFF limited`}, "\n") + "\n",
		filepath.Join(r.hubHome, "ProgramData", "ssh", "sshd_config"): "AllowUsers owner\n",
	}}}
	r.hubEnv = &module.Env{Config: config.Default(), Stdout: io.Discard, Stderr: io.Discard}
	r.hubEnv.Config.Role = config.RoleHub
	fp := func(k string) string { s, _ := Fingerprint(k); return s }
	r.hubEnv.Config.Edges = []config.Edge{
		{Name: "builder@this", Key: fp(keyOwn), Addresses: []string{"192.0.2.1"}},
		{Name: "ana@laptop", Key: fp(keyA), Addresses: []string{"192.0.2.8"}}, // keyB has no name
	}

	hub := config.Hub{Host: "192.0.2.5", User: "owner", KeyFile: writeTestKey(t, home, keyOwn), Addresses: []string{"203.0.113.5"}}
	if err := r.env.Config.Update(func(c *config.Config) error { c.Hub = hub; return nil }); err != nil {
		t.Fatal(err)
	}
	r.env.Transport, r.env.HubOps = r, module.IndexHubOps(mod{}.HubOps())
	r.env.LayoutFn = func(context.Context) (layout.Layout, error) { return layout.Layout{Binary: "gitsi"}, nil }

	oldPublish := publishHubSelf
	publishHubSelf = func(_, dst string) (string, error) { r.published = append(r.published, dst); return "", nil }
	t.Cleanup(func() { publishHubSelf = oldPublish })
	oldMachine, oldCheck := hubMachine, initConnectionCheck
	hubMachine = func() (System, error) { return r.hub, nil }
	initConnectionCheck = func(_ context.Context, tr *transport.SSHExec) (transport.Result, error) {
		r.logins = append(r.logins, tr.User+"@"+tr.Host)
		return transport.Result{Stdout: "gitsi-ok"}, nil
	}
	t.Cleanup(func() { hubMachine, initConnectionCheck = oldMachine, oldCheck })
	withScanner(t, func(_ context.Context, host string, port int) (string, error) {
		return transport.HostKeyName(host, port) + " " + edPub, nil
	})
	return r
}

// The hub runs gitsi from this machine's gitsi folder to copy here, wherever gitsi was installed.
func TestReserveLeavesGitsiWhereTheHubRunsIt(t *testing.T) {
	r := newReserveTest(t)
	r.mustReserve("-dry-run")
	if len(r.published) != 0 {
		t.Errorf("-dry-run published %v", r.published)
	}
	r.mustReserve()
	if want := filepath.FromSlash(layout.ForHub(r.env.Config, os.Getenv("HOME")).Binary); !slices.Equal(r.published, []string{want}) {
		t.Errorf("published = %v, want %s", r.published, want)
	}
}

func (r *reserveTest) reserve(args ...string) error {
	return r.setup(append([]string{"-reserve", "-host", "192.0.2.1"}, args...)...)
}

// introduced are the reserves the hub tells the edges about.
func (r *reserveTest) introduced() []machines.Machine {
	for _, k := range []string{"HOME", "USERPROFILE"} { // the hub's own identity
		edge := os.Getenv(k)
		os.Setenv(k, r.hubHome)
		defer os.Setenv(k, edge)
	}
	list, err := machines.Register{Dir: filepath.Join(r.hubHome, ".gitsi", machines.Folder)}.Reserves("")
	if err != nil {
		r.t.Fatal(err)
	}
	return list
}

func (r *reserveTest) mustReserve(args ...string) {
	r.t.Helper()
	if err := r.reserve(args...); err != nil {
		r.t.Fatalf("%v\n%s", err, r.out)
	}
}

func TestReserveAdmitsTheHubAndItsEdgesAndStaysAnEdge(t *testing.T) {
	r := newReserveTest(t)
	r.mustReserve()
	if got, want := r.sys.files[r.keys], strings.Join([]string{keyHub, keyA, keyB}, "\n")+"\n"; got != want {
		t.Errorf("authorized keys = %q, want %q", got, want)
	}
	// the unnamed key may come from any address the hub admits
	if want := []string{"192.0.2.5", "203.0.113.5", "192.0.2.8", "192.0.2.1", "198.51.100.0/24"}; !slices.Equal(r.sys.admitted, want) {
		t.Errorf("admitted = %v, want %v", r.sys.admitted, want)
	}
	if c := r.env.Config; c.Role != config.RoleEdge || c.Hub.Host != "192.0.2.5" || c.Reserve != (config.Reserve{Host: "192.0.2.1", Port: 22}) || len(c.Edges) != 3 {
		t.Errorf("configuration = %+v", c)
	}
	if !slices.Equal(r.logins, []string{"builder@192.0.2.1"}) {
		t.Errorf("the hub must log in to it: %v", r.logins)
	}
	if known, _ := os.ReadFile(filepath.Join(r.hubHome, ".ssh", "known_hosts")); !strings.Contains(string(known), "192.0.2.1 ssh-ed25519") {
		t.Errorf("the hub must pin its key: %q", known)
	}
	if list := r.introduced(); len(list) != 1 || list[0].Reserve.Host != "192.0.2.1" || list[0].Reserve.User != "builder" || list[0].Reserve.HostKey != edFP {
		t.Errorf("the hub introduces %+v", list)
	}
	if !strings.Contains(r.out.String(), "limited is left out") || !strings.Contains(r.out.String(), "tunnel: none") {
		t.Errorf("output:\n%s", r.out)
	}
}

func TestReserveFollowsWhatTheHubAdmits(t *testing.T) {
	r := newReserveTest(t)
	r.sys.files[r.keys] = keyOld + "\n"
	r.mustReserve()
	if !strings.Contains(r.out.String(), "a key the hub does not know") {
		t.Errorf("a key from before must be told:\n%s", r.out)
	}
	r.hubEnv.Config.Edges = r.hubEnv.Config.Edges[:1]
	r.hub.files[r.hubKeys] = keyOwn + "\n" + keyB + "\n"
	r.mustReserve()
	if got, want := r.sys.files[r.keys], strings.Join([]string{keyOld, keyHub, keyB}, "\n")+"\n"; got != want {
		t.Errorf("the edge the hub removed still enters: %q, want %q", got, want)
	}
	if err := r.edges("ls"); err != nil || !strings.Contains(r.out.String(), "owner@") {
		t.Errorf("a reserve lists who it admits: %v\n%s", err, r.out)
	}
}

func TestReserveSavesOnlyATunnelThatLeadsHere(t *testing.T) {
	r := newReserveTest(t)
	var asked []string
	withTunnelScanner(t, keyA, &asked)
	refuses(t, "tunnel to another machine", r.reserve("-tunnel", "ssh2.example.com"), "another machine answers behind it")
	if list := r.introduced(); len(list) != 1 || list[0].Reserve.TunnelHost != "" {
		t.Errorf("it still serves its own network, without that tunnel: %+v", list)
	}
	if r.env.Config.Reserve.TunnelHost != "" {
		t.Error("a tunnel that leads elsewhere was saved")
	}
	withTunnelScanner(t, edPub, &asked)
	r.mustReserve("-tunnel", "ssh2.example.com")
	r.mustReserve() // running it again keeps the tunnel
	if list := r.introduced(); len(list) != 1 || list[0].Reserve.TunnelHost != "ssh2.example.com" {
		t.Errorf("the hub introduces %+v", list)
	}
	if r.env.Config.Reserve.TunnelHost != "ssh2.example.com" || asked[len(asked)-1] != "ssh2.example.com gitsi tunnel-proxy %h builder" {
		t.Errorf("reserve = %+v, asked %q", r.env.Config.Reserve, asked)
	}
}

func TestReserveRefusesWithoutChangingAnything(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		prepare    func(*reserveTest)
		args       []string
	}{
		{"on the hub", "this machine is the hub", func(r *reserveTest) { r.env.Config.Role = config.RoleHub }, nil},
		{"without a hub", "has no hub yet", func(r *reserveTest) { r.env.Config.Hub = config.Hub{} }, nil},
		{"with an edge's flags", "-edge-ip does not go with -reserve", nil, []string{"-edge-ip", "192.0.2.8"}},
		{"another machine's address", "not an address of this machine", nil, []string{"-host", "192.0.2.99"}},
		{"the hub's tunnel", "leads to the hub", func(r *reserveTest) { r.env.Config.Hub.TunnelHost = "ssh.example.com" }, []string{"-tunnel", "ssh.example.com"}},
		{"keys the hub cannot read", "nothing was changed", func(r *reserveTest) { delete(r.hub.files, r.hubKeys) }, nil},
		{"an older hub", "no operation", func(r *reserveTest) { r.Transport = nil; r.env.Transport = oldHub{r} }, nil},
		{"dry run", "", nil, []string{"-dry-run"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newReserveTest(t)
			if tc.prepare != nil {
				tc.prepare(r)
			}
			err := r.reserve(tc.args...)
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Fatalf("error = %v, want %q", err, tc.want)
			}
			if len(r.sys.files) != 2 || len(r.sys.scripts) != 0 || len(r.sys.runs) != 0 || r.env.Config.Reserve.Host != "" {
				t.Fatalf("something changed: files %v, scripts %v", keys(r.sys.files), r.sys.scripts)
			}
		})
	}
	refuses(t, "-tunnel alone", newTestHub(t).setup("-tunnel", "ssh.example.com"), "goes with -reserve")
}

// oldHub knows none of these operations.
type oldHub struct{ *reserveTest }

func (o oldHub) Call(ctx context.Context, _ string, in io.Reader, out, stderr io.Writer) (int, error) {
	return 0, hubop.Serve(ctx, in, out, stderr, module.HubLookup(o.hubEnv, nil))
}

// A reserve the hub cannot enter is said to be so, and running it again goes on.
func TestReserveReportsThatTheHubCannotLogIn(t *testing.T) {
	r := newReserveTest(t)
	withScanner(t, func(context.Context, string, int) (string, error) { return "", errors.New("timed out") })
	refuses(t, "login", r.reserve(), "the hub could not log in to it at 192.0.2.1")
	if list := r.introduced(); len(list) != 0 {
		t.Errorf("it is introduced without a login: %+v", list)
	}
}

// Removing an edge on the hub does not reach a reserve: the user is told where else to do it.
func TestSetupHubRmNamesTheReserves(t *testing.T) {
	h := newTestHub(t)
	h.admit(t, "ana@laptop", "192.0.2.8", keyA)
	how := machines.Reserve{Reserve: config.Reserve{Host: "192.0.2.1", Port: 22}, User: "ana", HostKey: edFP}
	if err := machines.Of(h.env.Config).SetReserve(machines.Machine{ID: strings.Repeat("b", 32), Name: "ana@pc"}, how); err != nil {
		t.Fatal(err)
	}
	if err := h.edges("rm", "ana@laptop"); err != nil || !strings.Contains(h.out.String(), "It still logs in to ana@pc") {
		t.Fatalf("%v\n%s", err, h.out)
	}
}

// The user's own key and the hub's other data stay; what gitsi opened does not.
func TestAReserveStopsBeingOne(t *testing.T) {
	r := newReserveTest(t)
	const own = "ssh-ed25519 AAAAC3NzUSER me@phone"
	r.sys.files[r.keys] = own + "\n"
	r.mustReserve()
	off := func(args ...string) error {
		r.out.Reset()
		return setupHubForOSWith(t.Context(), r.env, append([]string{"-reserve", "-off"}, args...), "windows", func() bool { return true }, r.sys)
	}
	if err := off("-dry-run"); err != nil || r.env.Config.Reserve.Host == "" || len(r.sys.admitted) == 0 {
		t.Fatalf("the plan changed something: %v", err)
	}
	if err := off("-port", "22"); err == nil {
		t.Error("-port was accepted")
	}
	hub := r.env.Transport
	r.env.Transport = nil // the hub is off: it closes anyway
	r.sys.scripts = nil
	if err := off(); err == nil || !strings.Contains(err.Error(), "run this again") {
		t.Fatalf("%v", err)
	}
	if got := r.sys.files[r.keys]; got != own+"\n" {
		t.Errorf("keys = %q", got)
	}
	if c := r.env.Config; len(r.sys.admitted) != 0 || c.Reserve != (config.Reserve{}) || len(c.Edges) != 0 || c.Role != config.RoleEdge || c.Hub.Host != "192.0.2.5" {
		t.Errorf("admitted = %v, configuration = %+v", r.sys.admitted, c)
	}
	if ran := strings.Join(r.sys.scripts, "\n"); !strings.Contains(ran, "Stop-Service sshd") || !strings.Contains(ran, "-StartupType Manual") {
		t.Errorf("ran: %s", ran)
	}
	if cfg := r.sys.files[filepath.Join(os.Getenv("ProgramData"), "ssh", "sshd_config")]; cfg != stockSSHD {
		t.Errorf("sshd_config = %q", cfg)
	}
	if len(r.introduced()) != 1 {
		t.Fatal("the hub was told")
	}
	r.env.Transport = hub
	if err := off(); err != nil || len(r.introduced()) != 0 {
		t.Fatalf("%v, %v", err, r.introduced())
	}
}

// A step that fails leaves it a reserve still, and the next run finishes.
func TestEndingAReserveIsRunAgainAfterAFailure(t *testing.T) {
	r := newReserveTest(t)
	r.mustReserve()
	if err := endReserve(t.Context(), r.env, &failingSystem{fakeSystem: &r.sys.fakeSystem, failPS: "Remove-NetFirewallRule"}, false); err == nil || r.env.Config.Reserve.Host == "" {
		t.Fatalf("%v", err)
	}
	if err := endReserve(t.Context(), r.env, r.sys, false); err != nil || len(r.sys.admitted) != 0 || strings.TrimSpace(r.sys.files[r.keys]) != "" {
		t.Fatalf("%v, admitted %v, keys %q", err, r.sys.admitted, r.sys.files[r.keys])
	}
}

// Installed again, it has another host key than the one the hub remembers.
func TestReserveSaysWhereToForgetTheOldHostKey(t *testing.T) {
	r := newReserveTest(t)
	if err := os.WriteFile(filepath.Join(r.hubHome, ".ssh", "known_hosts"), []byte("192.0.2.1 ssh-ed25519 "+strings.Fields(keyA)[1]+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	refuses(t, "another host key", r.reserve(), "on the hub: ssh-keygen -R 192.0.2.1")
}

type unreadableSSHD struct{ *firewallSystem }

func (u unreadableSSHD) ReadFile(p string) ([]byte, error) {
	if filepath.Base(p) == "sshd_config" {
		return nil, errors.New("in use")
	}
	return u.firewallSystem.ReadFile(p)
}

// Not knowing whether sshd is open is not the same as closed.
func TestEndingAReserveNeedsItsConfiguration(t *testing.T) {
	r := newReserveTest(t)
	r.mustReserve()
	refuses(t, "sshd_config", endReserve(t.Context(), r.env, unreadableSSHD{r.sys}, false), "nothing was changed")
	if r.env.Config.Reserve.Host == "" || len(r.env.Config.Edges) == 0 {
		t.Errorf("%+v", r.env.Config)
	}
}

// The messages of gitsi say to run 'gitsi setup hub -reserve' again: that keeps the port, as it keeps the tunnel.
func TestReserveKeepsItsPort(t *testing.T) {
	r := newReserveTest(t)
	port := func() int { return r.env.Config.Reserve.Port }
	r.mustReserve()
	if port() != 22 {
		t.Errorf("port = %d", port())
	}
	r.mustReserve("-port", "2222")
	r.mustReserve()
	if list := r.introduced(); port() != 2222 || len(list) != 1 || list[0].Reserve.Port != 2222 {
		t.Errorf("port = %d, the hub introduces %+v", port(), list)
	}
	r.mustReserve("-port", "22")
	if port() != 22 {
		t.Errorf("port = %d", port())
	}
}

// A machine that was the hub may still let its own key in: the hub knows it, and it is no stranger.
func TestReserveDoesNotWarnOfItsOwnKey(t *testing.T) {
	r := newReserveTest(t)
	r.sys.files[r.keys] = keyOwn + "\n"
	r.mustReserve()
	if strings.Contains(r.out.String(), "does not know") {
		t.Errorf("output:\n%s", r.out)
	}
}

// The key of a reserve may be registered under its address, or under no name: removing it must not leave the copies going there.
func TestRemovingTheKeyOfAReserveEndsItsCopies(t *testing.T) {
	how := machines.Reserve{Reserve: config.Reserve{Host: "192.0.2.8", Port: 22}, User: "ana", HostKey: edFP}
	prepare := func(t *testing.T) (*testHub, machines.Register) {
		h := newTestHub(t)
		if err := h.env.Config.Update(func(c *config.Config) error {
			c.Role, c.Home = config.RoleHub, filepath.ToSlash(t.TempDir())
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		reg := machines.Of(h.env.Config)
		if err := reg.SetReserve(machines.Machine{ID: strings.Repeat("b", 32), Name: "ana@pc"}, how); err != nil {
			t.Fatal(err)
		}
		return h, reg
	}
	ended := func(t *testing.T, h *testHub, reg machines.Register) {
		t.Helper()
		if list, err := reg.Reserves(""); err != nil || len(list) != 0 {
			t.Errorf("it still gets copies: %+v %v\n%s", list, err, h.out)
		}
	}
	t.Run("under its address", func(t *testing.T) {
		h, reg := prepare(t)
		h.admit(t, "192.0.2.8", "192.0.2.8", keyA)
		if err := h.edges("rm", "192.0.2.8"); err != nil || !strings.Contains(h.out.String(), "no more copies") {
			t.Fatalf("%v\n%s", err, h.out)
		}
		ended(t, h, reg)
	})
	t.Run("under no name", func(t *testing.T) {
		h, reg := prepare(t)
		h.sys.files[h.keys] = keyB + "\n"
		fp, _ := Fingerprint(keyB)
		if err := h.edges("rm", fp); err != nil || !strings.Contains(h.out.String(), "To stop it: gitsi setup hub rm ana@pc") {
			t.Fatalf("%v\n%s", err, h.out)
		}
		if err := h.edges("rm", "ana@pc"); err != nil || !strings.Contains(h.out.String(), "no more copies") {
			t.Fatalf("%v\n%s", err, h.out)
		}
		ended(t, h, reg)
	})
}

// An address may be another machine's by now: a key with a name of its own does not take a reserve out for being at the same one.
func TestRemovingAnEdgeAtTheAddressOfAReserveKeepsIt(t *testing.T) {
	h := newTestHub(t)
	if err := h.env.Config.Update(func(c *config.Config) error {
		c.Role, c.Home = config.RoleHub, filepath.ToSlash(t.TempDir())
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	reg := machines.Of(h.env.Config)
	how := machines.Reserve{Reserve: config.Reserve{Host: "192.0.2.8", Port: 22}, User: "ana", HostKey: edFP}
	if err := reg.SetReserve(machines.Machine{ID: strings.Repeat("b", 32), Name: "ana@pc"}, how); err != nil {
		t.Fatal(err)
	}
	h.admit(t, "bob@pc2", "192.0.2.8", keyA)
	if err := h.edges("rm", "bob@pc2"); err != nil || strings.Contains(h.out.String(), "no more copies") {
		t.Fatalf("%v\n%s", err, h.out)
	}
	if list, err := reg.Reserves(""); err != nil || len(list) != 1 {
		t.Errorf("reserves: %+v %v", list, err)
	}
}
