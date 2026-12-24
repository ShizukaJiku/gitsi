package provision

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/fault"
	"github.com/ShizukaJiku/gitsi/internal/gitx"
	"github.com/ShizukaJiku/gitsi/internal/hub"
	"github.com/ShizukaJiku/gitsi/internal/hubview"
	"github.com/ShizukaJiku/gitsi/internal/layout"
	"github.com/ShizukaJiku/gitsi/internal/machines"
	"github.com/ShizukaJiku/gitsi/internal/module"
	"github.com/ShizukaJiku/gitsi/internal/proto"
	"github.com/ShizukaJiku/gitsi/internal/transport"
	"time"
)

const idOld, idPC, idX = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", "cccccccccccccccccccccccccccccccc"

// followTest is an edge whose hub was 192.0.2.5, and the machines that answer it: what each one says over the real protocol.
type followTest struct {
	t     *testing.T
	cfg   *config.Config
	home  string
	hosts map[string]hub.Config
	keys  map[string]string // host -> the key it presents; edPub when missing
}

type servedHub struct {
	transport.Transport
	cfg hub.Config
}

func (s servedHub) Stream(context.Context, string) (transport.Stream, error) {
	client, server := net.Pipe()
	go func() {
		rw := proto.Armor(server)
		_ = hub.Serve(context.Background(), rw, rw, s.cfg)
		server.Close()
	}()
	return client, nil
}

var errSilent = &fault.Error{Kind: fault.Unreachable, Msg: "the hub does not answer"}

func newFollowTest(t *testing.T) *followTest {
	t.Helper()
	env, _, home := edgeEnv(t)
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(home, "gitconfig"))
	f := &followTest{t: t, cfg: env.Config, home: home, hosts: map[string]hub.Config{}, keys: map[string]string{}}
	err := f.cfg.Update(func(c *config.Config) error {
		c.Hub = config.Hub{Host: "192.0.2.5", User: "owner", KeyFile: filepath.Join(home, ".ssh", "gitsi_ed25519"), Alias: "gitsi-hub"}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	oldGreet := greetHub
	greetHub = func(ctx context.Context, h config.Hub) (layout.Layout, hubview.Announced, error) {
		served, ok := f.hosts[h.Host]
		if !ok {
			return layout.Layout{}, hubview.Announced{}, errSilent
		}
		return (&hubview.Resolver{Transport: servedHub{cfg: served}, Config: &config.Config{Hub: h}, CachePath: os.DevNull}).Announce(ctx)
	}
	t.Cleanup(func() { greetHub = oldGreet })
	withScanner(t, func(_ context.Context, host string, port int) (string, error) {
		if _, ok := f.hosts[host]; !ok {
			return "", errors.New("timed out")
		}
		key := f.keys[host]
		if key == "" {
			key = edPub
		}
		return transport.HostKeyName(host, port) + " " + key, nil
	})
	// what the edge knew of the hub it had
	f.rules("192.0.2.5", idOld, 0, "C:/old/repos")
	f.used()
	return f
}

// rules makes host answer as a hub with that term (0: none).
func (f *followTest) rules(host, id string, term int, repos string) {
	info := layout.Layout{Home: "C:/g", Binary: "C:/g/gitsi.exe", Mailbox: "C:/g/mailbox", Jobs: "C:/g/jobs", Repos: repos}.Info()
	info["version"], info["os"], info["hub-ops"], info["id"] = "5.0.0", "windows", "1", id
	if term > 0 {
		info["term"] = strconv.Itoa(term)
	}
	f.hosts[host] = hub.Config{Agent: "t", Info: info}
}

// used is any command against the edge's hub: it leaves its layout in the cache.
func (f *followTest) used() {
	f.t.Helper()
	if _, _, err := (&hubview.Resolver{Transport: servedHub{cfg: f.hosts[f.cfg.Hub.Host]}, Config: f.cfg}).Refresh(f.t.Context()); err != nil {
		f.t.Fatal(err)
	}
}

// ceded makes host answer that the hub is m.
func (f *followTest) ceded(host string, m machines.Mandate) {
	raw, _ := json.Marshal(m)
	f.hosts[host] = hub.Config{Moved: &proto.ErrorPayload{Message: m.MovedMessage(), Moved: raw}}
}

func pcAt(host string) machines.Machine {
	return machines.Machine{ID: idPC, Alias: "pc", Name: "ana@PC", Reserve: machines.Reserve{Reserve: config.Reserve{Host: host, Port: 22}, User: "ana", HostKey: edFP}}
}

// ask greets the edge's hub, as any command does, and follows what comes out.
func (f *followTest) ask() (string, error) {
	f.t.Helper()
	_, _, err := greetHub(f.t.Context(), f.cfg.Hub)
	if err == nil {
		f.t.Fatal("the hub answered as a hub")
	}
	return FollowHub(f.t.Context(), f.cfg, err)
}

func (f *followTest) follows(want string) {
	f.t.Helper()
	got, err := f.ask()
	if err != nil || got != want {
		f.t.Fatalf("followed %q, want %q (%v)", got, want, err)
	}
	if saved, err := config.Load(); err != nil || saved.Hub.Host != f.cfg.Hub.Host {
		f.t.Fatalf("saved hub = %+v %v", saved.Hub, err)
	}
}

func (f *followTest) stays(want string) {
	f.t.Helper()
	got, err := f.ask()
	if got != "" || (want == "") != (err == nil) || err != nil && !strings.Contains(err.Error(), want) {
		f.t.Fatalf("followed %q, error %v; want none and %q", got, err, want)
	}
	if saved, _ := config.Load(); saved.Hub.Host != "192.0.2.5" || f.cfg.Hub.Host != "192.0.2.5" {
		f.t.Fatalf("the hub changed: %+v", saved.Hub)
	}
}

func TestAnEdgeFollowsTheHubToItsNewMachine(t *testing.T) {
	f := newFollowTest(t)
	if err := f.cfg.Update(func(c *config.Config) error { c.Hub.Pairing = "mine"; return nil }); err != nil {
		t.Fatal(err)
	}
	f.ceded("192.0.2.5", machines.Mandate{Term: 1, Hub: pcAt("192.0.2.1")})
	f.stays("cannot use it yet") // it does not answer yet
	f.rules("192.0.2.1", idPC, 0, "C:/new/repos")
	f.stays("does not say that it is the hub yet")
	f.rules("192.0.2.1", idPC, 1, "C:/new/repos")
	f.follows("pc")
	if h := f.cfg.Hub; h.Host != "192.0.2.1" || h.User != "ana" || h.Port != 0 || h.KeyFile == "" || h.Alias != "gitsi-hub" || h.Pairing != "mine" {
		t.Errorf("hub = %+v", h)
	}
	if known, err := machines.KnownMandate(); err != nil || known.Term != 1 || known.Hub.ID != idPC {
		t.Errorf("mandate = %+v %v", known, err)
	}
	ssh, _ := os.ReadFile(filepath.Join(f.home, ".ssh", "config"))
	if !strings.Contains(string(ssh), "HostName 192.0.2.1") || strings.Contains(string(ssh), "192.0.2.5") {
		t.Errorf("git goes to:\n%s", ssh)
	}
	if known := knownFingerprint(filepath.Join(f.home, ".ssh", "known_hosts"), "192.0.2.1", 0); known != edFP {
		t.Errorf("its key is not pinned: %q", known)
	}
}

// The machine that was the hub is off: the edge asks the ones it was introduced to.
func TestAnEdgeFindsTheHubAmongTheReserves(t *testing.T) {
	f := newFollowTest(t)
	x := pcAt("192.0.2.9")
	x.ID, x.Name, x.Alias = idX, "ana@X", "x"
	if _, err := machines.KeepReserves([]machines.Machine{x, pcAt("192.0.2.1")}); err != nil {
		t.Fatal(err)
	}
	delete(f.hosts, "192.0.2.5")
	f.rules("192.0.2.1", idPC, 0, "C:/new/repos") // a reserve that nobody made the hub
	f.stays("")
	f.ceded("192.0.2.9", machines.Mandate{Term: 2, Hub: pcAt("192.0.2.1")})
	f.rules("192.0.2.1", idPC, 2, "C:/new/repos")
	f.follows("pc")
}

// The machine it is sent to is lost too, and another one took its place: a reserve says so, although the one that was the hub does not
// know it yet.
func TestAnEdgeSentToALostHubAsksTheReserves(t *testing.T) {
	x := pcAt("192.0.2.9")
	x.ID, x.Name, x.Alias = idX, "ana@X", "x"
	for name, moved := range map[string]func(*followTest){
		"by the machine that was the hub": func(f *followTest) { f.ceded("192.0.2.5", machines.Mandate{Term: 2, Hub: x}) },
		"by a reserve": func(f *followTest) {
			delete(f.hosts, "192.0.2.5")
			f.ceded("192.0.2.7", machines.Mandate{Term: 2, Hub: x})
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFollowTest(t)
			other := pcAt("192.0.2.7")
			other.ID, other.Name, other.Alias = strings.Repeat("d", 32), "ana@Y", "y"
			if _, err := machines.KeepReserves([]machines.Machine{other, x, pcAt("192.0.2.1")}); err != nil {
				t.Fatal(err)
			}
			moved(f)
			f.rules("192.0.2.1", idPC, 1, "C:/new/repos")
			f.stays("the hub is x now, but this machine cannot use it yet") // the pc is a hub of before x
			f.rules("192.0.2.1", idPC, 3, "C:/new/repos")
			f.follows("pc")
		})
	}
}

// A hub that changes network has an address on each. They are this edge's own knowledge, so they are kept while another machine is the hub.
func TestTheAddressesOfAHubComeBackWithIt(t *testing.T) {
	f := newFollowTest(t)
	addresses := []string{"192.0.2.5", "198.51.100.5"}
	err := errors.Join(os.MkdirAll(filepath.Join(f.home, ".ssh"), 0o700), os.WriteFile(filepath.Join(f.home, ".ssh", "known_hosts"), []byte("198.51.100.5 "+edPub+"\n"), 0o600), // the address it was paired on
		f.cfg.Update(func(c *config.Config) error { c.Hub.Addresses = addresses; return nil }))
	if err != nil {
		t.Fatal(err)
	}
	pc := pcAt("192.0.2.1")
	pc.Reserve.HostKey, _ = Fingerprint(keyOwn)
	f.keys["192.0.2.1"] = keyOwn
	f.ceded("192.0.2.5", machines.Mandate{Term: 1, Hub: pc})
	f.rules("192.0.2.1", idPC, 1, "C:/new/repos")
	f.follows("pc")
	f.used()
	if h := f.cfg.Hub; len(h.Addresses) != 0 {
		t.Fatalf("the new hub has the addresses of the other: %+v", h)
	}
	old := pcAt("192.0.2.77") // how the new hub reaches it
	old.ID, old.Alias = idOld, "laptop"
	f.ceded("192.0.2.1", machines.Mandate{Term: 2, Hub: old})
	f.rules("192.0.2.77", idOld, 2, "C:/old/repos")
	f.follows("laptop")
	if h := f.cfg.Hub; h.Host != "192.0.2.77" || !slices.Equal(h.Addresses, append(addresses, "192.0.2.77")) {
		t.Fatalf("hub = %+v", h)
	}
}

func TestAnEdgeDoesNotFollowWhatItCannotTrust(t *testing.T) {
	t.Run("an older term", func(t *testing.T) {
		f := newFollowTest(t)
		LearnMandate(hubview.Announced{ID: idOld, Term: 3})
		f.rules("192.0.2.1", idPC, 2, "C:/new/repos")
		f.ceded("192.0.2.5", machines.Mandate{Term: 2, Hub: pcAt("192.0.2.1")})
		f.stays("older than what this machine knows")
	})
	t.Run("two hubs with the same term", func(t *testing.T) {
		f := newFollowTest(t)
		LearnMandate(hubview.Announced{ID: idX, Term: 2})
		f.rules("192.0.2.1", idPC, 2, "C:/new/repos")
		f.ceded("192.0.2.5", machines.Mandate{Term: 2, Hub: pcAt("192.0.2.1")})
		f.stays("older than what this machine knows")
	})
	t.Run("another host key", func(t *testing.T) {
		f := newFollowTest(t)
		f.rules("192.0.2.1", idPC, 1, "C:/new/repos")
		f.keys["192.0.2.1"] = keyA
		f.ceded("192.0.2.5", machines.Mandate{Term: 1, Hub: pcAt("192.0.2.1")})
		f.stays("does not match the expected one")
	})
	t.Run("another machine with that key", func(t *testing.T) {
		f := newFollowTest(t)
		f.rules("192.0.2.1", idX, 1, "C:/new/repos")
		f.ceded("192.0.2.5", machines.Mandate{Term: 1, Hub: pcAt("192.0.2.1")})
		f.stays("does not say that it is the hub yet")
	})
	t.Run("itself", func(t *testing.T) {
		f := newFollowTest(t)
		me := pcAt("192.0.2.1")
		me.ID, _ = machines.LocalID()
		f.rules("192.0.2.1", me.ID, 1, "C:/new/repos")
		f.ceded("192.0.2.5", machines.Mandate{Term: 1, Hub: me})
		f.stays("")
	})
	t.Run("another failure", func(t *testing.T) {
		f := newFollowTest(t)
		if hub, err := FollowHub(t.Context(), f.cfg, errors.New("permission denied")); hub != "" || err != nil {
			t.Fatalf("%q %v", hub, err)
		}
	})
}

// Away from the hub's network the new one is reached through its own tunnel, with this edge's command.
func TestAnEdgeFollowsThroughTheTunnelOfTheNewHub(t *testing.T) {
	f := newFollowTest(t)
	pc := pcAt("192.0.2.1")
	pc.Reserve.TunnelHost = "ssh2.example.com"
	f.rules("192.0.2.1", idPC, 1, "C:/new/repos")
	f.keys["192.0.2.1"] = keyA // on this network that address is somebody else's
	var asked []string
	withTunnelScanner(t, edPub, &asked)
	f.ceded("192.0.2.5", machines.Mandate{Term: 1, Hub: pc})
	f.follows("pc")
	if h := f.cfg.Hub; h.TunnelHost != "ssh2.example.com" || h.TunnelCommand != defaultTunnelCommand || len(asked) != 1 {
		t.Errorf("hub = %+v, asked %q", h, asked)
	}
}

// Every clone keeps working without being touched, also after the hub changes twice and comes back.
func TestTheRemotesOfTheClonesFollowTheHub(t *testing.T) {
	f := newFollowTest(t)
	clone := t.TempDir()
	g := gitx.New(clone)
	for _, args := range [][]string{{"init", "-q"}, {"remote", "add", "hub", "gitsi-hub:C:/old/repos/app.git"}, {"remote", "add", "origin", "https://example.com/app.git"}} {
		if _, err := g.Out(t.Context(), args...); err != nil {
			t.Fatal(err)
		}
	}
	goes := func(want string) {
		t.Helper()
		if got, err := g.Out(t.Context(), "remote", "get-url", "--push", "hub"); err != nil || got != want {
			t.Fatalf("git goes to %q, want %q (%v)", got, want, err)
		}
	}
	f.ceded("192.0.2.5", machines.Mandate{Term: 1, Hub: pcAt("192.0.2.1")})
	f.rules("192.0.2.1", idPC, 1, "C:/new/repos")
	f.follows("pc")
	goes("gitsi-hub:C:/new/repos/app.git")
	f.used()

	x := pcAt("192.0.2.9")
	x.ID, x.Alias = idX, "x"
	f.ceded("192.0.2.1", machines.Mandate{Term: 2, Hub: x})
	f.rules("192.0.2.9", idX, 2, "D:/third/repos")
	f.follows("x")
	goes("gitsi-hub:D:/third/repos/app.git")
	f.used()

	old := pcAt("192.0.2.5")
	old.ID, old.Alias = idOld, "laptop"
	f.ceded("192.0.2.9", machines.Mandate{Term: 3, Hub: old})
	f.rules("192.0.2.5", idOld, 3, "C:/old/repos")
	f.follows("laptop")
	goes("gitsi-hub:C:/old/repos/app.git")
	if got, _ := g.Out(t.Context(), "remote", "get-url", "origin"); got != "https://example.com/app.git" {
		t.Fatalf("origin changed: %s", got)
	}
}

func TestReachChecksTheMachineBeforeUsingIt(t *testing.T) {
	f := newFollowTest(t)
	pc := pcAt("192.0.2.1")
	if _, err := Reach(t.Context(), f.cfg, pc); err == nil || !strings.Contains(err.Error(), "could not reach pc") {
		t.Fatalf("it is off: %v", err)
	}
	f.rules("192.0.2.1", idPC, 0, "C:/r")
	reach := func(cfg *config.Config) *transport.SSHExec {
		t.Helper()
		s, err := Reach(t.Context(), cfg, pc)
		if err != nil {
			t.Fatal(err)
		}
		return s.(*transport.SSHExec)
	}
	if s := reach(f.cfg); s.Host != "192.0.2.1" || s.User != "ana" || s.KeyFile != f.cfg.Hub.KeyFile || s.Proxy != nil {
		t.Errorf("from an edge: %+v", s)
	}
	if s := reach(&config.Config{Role: config.RoleHub}); s.Host != "192.0.2.1" || filepath.Base(s.KeyFile) != "gitsi_ed25519" {
		t.Errorf("from the hub: %+v", s)
	}
	if s := reach(&config.Config{Role: config.RoleHub, Hub: config.Hub{KeyFile: f.cfg.Hub.KeyFile + "_work"}}); filepath.Base(s.KeyFile) != "gitsi_ed25519_work" {
		t.Errorf("from a hub that was an edge with a key of its own: %+v", s)
	}

	// on another network that address is another machine: only its tunnel leads to it
	var asked []string
	withTunnelScanner(t, edPub, &asked)
	f.keys["192.0.2.1"] = keyOwn
	if _, err := Reach(t.Context(), f.cfg, pc); err == nil || len(asked) != 0 {
		t.Fatalf("a machine with another key: %v %v", err, asked)
	}
	pc.Reserve.TunnelHost = "pc.example.com"
	if s := reach(f.cfg); s.Proxy == nil || s.Proxy.Host != "pc.example.com" || s.Locate == nil || len(asked) != 1 {
		t.Errorf("through the tunnel: %+v %v", s, asked)
	}
	if f.cfg.Hub.Host != "192.0.2.5" || readRoute() != (route{}) {
		t.Error("the way to the hub changed")
	}
}

// The old key of an edge is on the new hub too, so the edge still has to know which one it is to retire it there.
func TestAnEdgeThatFollowsKeepsTheKeyToRetire(t *testing.T) {
	f := newFollowTest(t)
	old := filepath.Join(f.home, ".ssh", "gitsi_ed25519.old")
	if err := f.cfg.Update(func(c *config.Config) error { c.Hub.PrevKeyFile = old; return nil }); err != nil {
		t.Fatal(err)
	}
	f.ceded("192.0.2.5", machines.Mandate{Term: 1, Hub: pcAt("192.0.2.1")})
	f.rules("192.0.2.1", idPC, 1, "C:/new/repos")
	f.follows("pc")
	if got := f.cfg.Hub.PrevKeyFile; got != old {
		t.Errorf("key to retire = %q, want %q", got, old)
	}
}

type silentHub struct{ transport.Transport }

func (silentHub) Call(context.Context, string, io.Reader, io.Writer, io.Writer) (int, error) {
	return -1, errSilent
}

// -dry-run says which machine is the hub now, and goes on using the one it used.
func TestForceDryRunFollowsNobody(t *testing.T) {
	f := newFollowTest(t)
	if _, err := machines.KeepReserves([]machines.Machine{pcAt("192.0.2.1")}); err != nil {
		t.Fatal(err)
	}
	delete(f.hosts, "192.0.2.5")
	f.rules("192.0.2.1", idPC, 1, "C:/new/repos")
	var out bytes.Buffer
	env := &module.Env{Config: f.cfg, Transport: silentHub{}, Stdin: strings.NewReader(""), Stdout: &out, Stderr: &out, HubOps: module.IndexHubOps(mod{}.HubOps()),
		LayoutFn: func(context.Context) (layout.Layout, error) { return layout.Layout{Binary: "gitsi"}, nil }}
	path, _ := config.Path()
	before, _ := os.ReadFile(path)
	if err := forceHere(t.Context(), env, f.home, true, true); err != nil || !strings.Contains(out.String(), "The hub is pc now") || !strings.Contains(out.String(), "Nothing was changed") {
		t.Errorf("%v\n%s", err, &out)
	}
	known, err := machines.KnownMandate()
	if after, _ := os.ReadFile(path); !bytes.Equal(before, after) || f.cfg.Hub.Host != "192.0.2.5" || err != nil || known.Term != 0 {
		t.Errorf("it changed the hub: %+v %+v %v", f.cfg.Hub, known, err)
	}
	if exists(filepath.Join(f.home, ".ssh", "config")) || exists(filepath.Join(f.home, "gitconfig")) {
		t.Error("it changed the configuration of ssh or git")
	}
}

// Paired by hand with an earlier hub, or with another one, the clones go to its folder and not to that of the hub the edge followed.
func TestTheClonesGoToTheHubPairedByHand(t *testing.T) {
	f := newFollowTest(t)
	f.ceded("192.0.2.5", machines.Mandate{Term: 1, Hub: pcAt("192.0.2.1")})
	f.rules("192.0.2.1", idPC, 1, "C:/new/repos")
	f.follows("pc")
	git := func(args ...string) string {
		out, _ := gitx.New("").Out(t.Context(), args...)
		return strings.TrimSpace(out)
	}
	goes := func(url, want string) {
		t.Helper()
		if got := git("ls-remote", "--get-url", url); got != want {
			t.Errorf("%s goes to %s, want %s", url, got, want)
		}
	}
	git("config", "--global", "url.https://mirror.example.com/.insteadOf", "https://example.com/")
	goes("gitsi-hub:C:/old/repos/api.git", "gitsi-hub:C:/new/repos/api.git")
	pointClones(t.Context(), &module.Env{Config: f.cfg, Stderr: io.Discard}, "C:/third/repos")
	goes("gitsi-hub:C:/old/repos/api.git", "gitsi-hub:C:/third/repos/api.git")
	pointClones(t.Context(), &module.Env{Config: f.cfg, Stderr: io.Discard}, "C:/old/repos")
	goes("gitsi-hub:C:/old/repos/api.git", "gitsi-hub:C:/old/repos/api.git")

	git("config", "--global", "url.gitsi-hub:C:/new/repos/.insteadOf", "gitsi-hub:C:/old/repos/")
	if err := dropCloneRules(t.Context(), f.cfg, f.home); err != nil {
		t.Fatal(err)
	}
	goes("gitsi-hub:C:/old/repos/api.git", "gitsi-hub:C:/old/repos/api.git")
	goes("https://example.com/x", "https://mirror.example.com/x") // the user's own
}

// The hub was last asked on another network, and the clones follow it all the same.
func TestTheClonesFollowAHubThatChangedItsAddress(t *testing.T) {
	f := newFollowTest(t)
	f.hosts["198.51.100.5"] = f.hosts["192.0.2.5"]
	if err := f.cfg.Update(func(c *config.Config) error {
		c.Hub.Host, c.Hub.Addresses = "198.51.100.5", []string{"192.0.2.5", "198.51.100.5"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	f.ceded("198.51.100.5", machines.Mandate{Term: 1, Hub: pcAt("192.0.2.1")})
	f.rules("192.0.2.1", idPC, 1, "C:/new/repos")
	f.follows("pc")
	if got, _ := gitx.New("").Out(t.Context(), "ls-remote", "--get-url", "gitsi-hub:C:/old/repos/api.git"); strings.TrimSpace(got) != "gitsi-hub:C:/new/repos/api.git" {
		t.Errorf("a clone goes to %s", got)
	}
}

// Without the folder the hub had, the clones cannot be redirected, and that is said.
func TestFollowingSaysThatTheClonesDoNot(t *testing.T) {
	f := newFollowTest(t)
	if err := os.Remove(filepath.Join(f.home, ".gitsi", "hub-layout.json")); err != nil {
		t.Fatal(err)
	}
	f.ceded("192.0.2.5", machines.Mandate{Term: 1, Hub: pcAt("192.0.2.1")})
	f.rules("192.0.2.1", idPC, 1, "C:/new/repos")
	g := gitx.New("")
	if _, err := g.Out(t.Context(), "config", "--global", "url.gitsi-hub:C:/old/repos/.insteadOf", "gitsi-hub:C:/older/repos/"); err != nil {
		t.Fatal(err)
	}
	if hub, err := f.ask(); hub != "pc" || err == nil || !strings.Contains(err.Error(), "gitsi share") {
		t.Errorf("followed %q: %v", hub, err)
	}
	// one that already followed another change does follow
	if got, _ := g.Out(t.Context(), "ls-remote", "--get-url", "gitsi-hub:C:/older/repos/api.git"); strings.TrimSpace(got) != "gitsi-hub:C:/new/repos/api.git" {
		t.Errorf("a clone goes to %s", got)
	}
}

// A machine that was the hub, paired by hand with the one of now, tells the edges that still use it where that one is.
func TestAPairedEdgeKnowsWhereTheHubIs(t *testing.T) {
	f := newFollowTest(t)
	if err := errors.Join(os.MkdirAll(filepath.Join(f.home, ".ssh"), 0o700), os.WriteFile(filepath.Join(f.home, ".ssh", "known_hosts"), []byte("192.0.2.5 "+edPub+"\n"), 0o600)); err != nil {
		t.Fatal(err)
	}
	learnPaired(f.cfg.Hub)(hubview.Announced{ID: idOld, Term: 2})
	m, ok := machines.Elsewhere(f.cfg)
	if r := m.Hub.Reserve; !ok || m.Term != 2 || m.Hub.ID != idOld || r.Host != "192.0.2.5" || r.User != "owner" || r.HostKey != edFP {
		t.Errorf("%+v %v", m, ok)
	}
}

// A later term of the same hub does not say how to reach it: what was known of that stays, for the edges that ask this machine.
func TestALaterTermKeepsTheWayToTheHub(t *testing.T) {
	f := newFollowTest(t)
	if _, err := machines.KeepMandate(machines.Mandate{Term: 1, Hub: pcAt("192.0.2.1")}); err != nil {
		t.Fatal(err)
	}
	LearnMandate(hubview.Announced{ID: idPC, Term: 3})
	if m, ok := machines.Elsewhere(f.cfg); !ok || m.Term != 3 || m.Hub.Reserve.Host != "192.0.2.1" {
		t.Errorf("%+v %v", m, ok)
	}
	LearnMandate(hubview.Announced{ID: idX, Term: 4})
	if m, err := machines.KnownMandate(); err != nil || m.Term != 4 || m.Hub.ID != idX || m.Hub.Reserve.Host != "" {
		t.Errorf("another hub at the address of the earlier one: %+v %v", m, err)
	}
}

// ~/.ssh/config cannot be written: the clones follow the hub anyway.
func TestTheClonesFollowWithoutTheSSHConfig(t *testing.T) {
	f := newFollowTest(t)
	file := filepath.Join(f.home, ".ssh", "config")
	if err := os.MkdirAll(file, 0o700); err != nil { // a folder in its place
		t.Fatal(err)
	}
	f.ceded("192.0.2.5", machines.Mandate{Term: 1, Hub: pcAt("192.0.2.1")})
	f.rules("192.0.2.1", idPC, 1, "C:/new/repos")
	if hub, err := f.ask(); hub != "pc" || err == nil {
		t.Fatalf("followed %q: %v", hub, err)
	}
	if got, _ := gitx.New("").Out(t.Context(), "ls-remote", "--get-url", "gitsi-hub:C:/old/repos/api.git"); strings.TrimSpace(got) != "gitsi-hub:C:/new/repos/api.git" {
		t.Errorf("a clone goes to %s", got)
	}
}

// What a cut, or a file in use, left undone after following the hub is ended by a later command.
func TestFollowingTheHubIsEndedLater(t *testing.T) {
	f := newFollowTest(t)
	config := filepath.Join(f.home, ".ssh", "config")
	if err := os.MkdirAll(config, 0o700); err != nil {
		t.Fatal(err)
	}
	f.ceded("192.0.2.5", machines.Mandate{Term: 1, Hub: pcAt("192.0.2.1")})
	f.rules("192.0.2.1", idPC, 1, "C:/new/repos")
	if hub, err := f.ask(); hub != "pc" || err == nil {
		t.Fatalf("followed %q: %v", hub, err)
	}
	// as if it had been cut before git was told anything
	err := errors.Join(os.Remove(config), os.WriteFile(filepath.Join(f.home, "gitconfig"), nil, 0o600))
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(f.home, ".gitsi", "follow.json")
	FinishFollowing(t.Context(), f.cfg)
	if !exists(file) || exists(config) {
		t.Fatal("it was tried again at once, or there is no record")
	}
	before := time.Now().Add(-2 * time.Minute)
	if err := os.Chtimes(file, before, before); err != nil {
		t.Fatal(err)
	}
	FinishFollowing(t.Context(), f.cfg)
	if b, err := os.ReadFile(config); err != nil || !strings.Contains(string(b), "HostName 192.0.2.1") {
		t.Errorf("ssh config: %s %v", b, err)
	}
	if got, _ := gitx.New("").Out(t.Context(), "ls-remote", "--get-url", "gitsi-hub:C:/old/repos/api.git"); strings.TrimSpace(got) != "gitsi-hub:C:/new/repos/api.git" {
		t.Errorf("a clone goes to %s", got)
	}
	if exists(file) {
		t.Error("it stays as not done")
	}
}

// A change of hub that is cut leaves the rules of the earlier ones: only they say where the clones of a hub of long ago go.
func TestACutChangeOfHubKeepsTheEarlierRules(t *testing.T) {
	const a, b, c = "gitsi-hub:C:/a/", "gitsi-hub:C:/b/", "gitsi-hub:C:/c/"
	goes := func(want string) {
		t.Helper()
		if got, err := gitx.New("").Out(t.Context(), "ls-remote", "--get-url", a+"x.git"); err != nil || got != want+"x.git" {
			t.Errorf("git goes to %q, want %q (%v)", got, want, err)
		}
	}
	followed := func() { // from a to b, as it was before the change that is cut
		t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(t.TempDir(), "gitconfig"))
		if err := redirectRemotes(t.Context(), gitx.New(""), "gitsi-hub", "C:/own", a, b); err != nil {
			t.Fatal(err)
		}
	}
	left := 0 // changes to the configuration before it is cut
	g := &gitx.Git{Run: func(ctx context.Context, dir string, args ...string) (string, string, error) {
		if slices.Contains(args, "--add") || slices.Contains(args, "--unset-all") {
			if left--; left < 0 {
				return "", "could not lock config file", errors.New("exit status 255")
			}
		}
		return gitx.ExecRunner(ctx, dir, args...)
	}}
	for n := range 3 {
		followed()
		left = n
		if err := redirectRemotes(t.Context(), g, "gitsi-hub", "C:/own", b, c); err == nil {
			t.Fatalf("cut after %d changes, and no error", n)
		}
		if out, _ := gitx.New("").Out(t.Context(), "config", "--global", "--get-regexp", "insteadof"); !strings.Contains(out, " "+a) {
			t.Fatalf("cut after %d changes, the rule of the first hub is gone: %s", n, out)
		}
	}
	for range 2 { // again, it changes nothing
		if err := redirectRemotes(t.Context(), gitx.New(""), "gitsi-hub", "C:/own", b, c); err != nil {
			t.Fatal(err)
		}
		goes(c)
		if out, _ := gitx.New("").Out(t.Context(), "config", "--global", "--get-regexp", "insteadof"); strings.Count(out, "insteadof") != 2 {
			t.Errorf("rules:\n%s", out)
		}
	}
}

// Another process pairs this machine with a third hub while -force looks for the one that was lost: it says so, and changes nothing.
func TestForceStopsWhenTheHubChangesMeanwhile(t *testing.T) {
	f := newFollowTest(t)
	other, x := pcAt("192.0.2.7"), pcAt("192.0.2.9")
	other.ID, other.Name, other.Alias = strings.Repeat("d", 32), "ana@Y", "y"
	x.ID, x.Name, x.Alias = idX, "ana@X", "x"
	self, err := machines.LocalID()
	err = errors.Join(err, machines.Of(f.cfg).KeepCopy(self, func(c *machines.Copy) { c.At = time.Now() }))
	if _, kerr := machines.KeepReserves([]machines.Machine{other, pcAt("192.0.2.1")}); err != nil || kerr != nil {
		t.Fatal(err, kerr)
	}
	delete(f.hosts, "192.0.2.5")
	f.ceded("192.0.2.7", machines.Mandate{Term: 2, Hub: x}) // and x does not answer
	f.rules("192.0.2.1", idPC, 3, "C:/new/repos")
	greet := greetHub
	greetHub = func(ctx context.Context, h config.Hub) (layout.Layout, hubview.Announced, error) {
		if h.Host == "192.0.2.1" {
			fresh, err := config.Load()
			if err = errors.Join(err, fresh.Update(func(c *config.Config) error { c.Hub.Host = "192.0.2.55"; return nil })); err != nil {
				t.Fatal(err)
			}
		}
		return greet(ctx, h)
	}
	var out bytes.Buffer
	env := &module.Env{Config: f.cfg, Transport: silentHub{}, Stdin: strings.NewReader(""), Stdout: &out, Stderr: &out, HubOps: module.IndexHubOps(mod{}.HubOps()),
		LayoutFn: func(context.Context) (layout.Layout, error) { return layout.Layout{Binary: "gitsi"}, nil }}
	if err := forceHere(t.Context(), env, f.home, false, true); err == nil || !strings.Contains(err.Error(), "run it again") || f.cfg.Role != config.RoleEdge {
		t.Errorf("%v\n%s", err, &out)
	}
}
