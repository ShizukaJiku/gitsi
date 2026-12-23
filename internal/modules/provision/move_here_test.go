package provision

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/devstack"
	"github.com/ShizukaJiku/gitsi/internal/fault"
	"github.com/ShizukaJiku/gitsi/internal/fsx"
	"github.com/ShizukaJiku/gitsi/internal/gitx"
	"github.com/ShizukaJiku/gitsi/internal/hub"
	"github.com/ShizukaJiku/gitsi/internal/hubop"
	"github.com/ShizukaJiku/gitsi/internal/hubview"
	"github.com/ShizukaJiku/gitsi/internal/layout"
	"github.com/ShizukaJiku/gitsi/internal/machines"
	"github.com/ShizukaJiku/gitsi/internal/mailbox"
	"github.com/ShizukaJiku/gitsi/internal/module"
	"github.com/ShizukaJiku/gitsi/internal/procx"
	"github.com/ShizukaJiku/gitsi/internal/proto"
	"github.com/ShizukaJiku/gitsi/internal/transport"
	"github.com/ShizukaJiku/gitsi/internal/winps"
)

// sshSystem keeps whether sshd runs, besides the firewall rule.
type sshSystem struct {
	firewallSystem
	running  bool
	startErr error // Start-Service sshd fails with it
}

func (s *sshSystem) PowerShell(ctx context.Context, script string) (string, error) {
	out, err := s.firewallSystem.PowerShell(ctx, script)
	if strings.Contains(script, "Stop-Service sshd") {
		s.running = false
	}
	if strings.Contains(script, "Start-Service sshd") {
		s.running = true
		err = errors.Join(err, s.startErr)
	}
	return out, err
}

// herePC is a whole machine: its home, its configuration and its (fake) SSH server.
type herePC struct {
	*hereTest
	name, home, addr, key string
	env                   *module.Env
	out                   *bytes.Buffer
	sys                   *sshSystem
	sessions              string // what listCommands prints
}

// hereTest is a hub and an edge that may replace it. Every operation runs with the real code of the machine that serves it.
type hereTest struct {
	*moveTest
	laptop, pc *herePC
	calls      []string // operations served, "<machine> <op>"
	fail       func(n int, call string) (before, after bool)
	twoHubs    bool
	dialed     map[string]string // address the hub logged in to -> the key it used
	docker     *fakeDocker       // nil: no machine has it
}

func (m *herePC) as(fn func()) {
	saved := map[string]string{}
	for k, v := range map[string]string{"HOME": m.home, "USERPROFILE": m.home, "USERNAME": m.name, "COMPUTERNAME": strings.ToUpper(m.name),
		"ProgramData": filepath.Join(m.home, "ProgramData"), "GIT_CONFIG_GLOBAL": filepath.Join(m.home, "gitconfig")} {
		saved[k] = os.Getenv(k)
		os.Setenv(k, v)
	}
	machine := hubMachine
	hubMachine = func() (System, error) { return m, nil }
	defer func() {
		hubMachine = machine
		for k, v := range saved {
			os.Setenv(k, v)
		}
	}()
	fn()
}

func (m *herePC) PowerShell(ctx context.Context, s string) (string, error) {
	if strings.HasSuffix(s, listCommands) {
		return m.sessions, nil
	}
	return m.sys.PowerShell(ctx, s)
}
func (m *herePC) Run(ctx context.Context, name string, args ...string) (string, error) {
	return m.sys.Run(ctx, name, args...)
}
func (m *herePC) ReadFile(p string) ([]byte, error)     { return m.sys.ReadFile(p) }
func (m *herePC) WriteFile(p string, data []byte) error { return m.sys.WriteFile(p, data) }
func (m *herePC) Logf(string, ...any)                   {}

func (m *herePC) lay() layout.Layout { return layout.ForHub(m.env.Config, m.home) }

func (m *herePC) reload() {
	m.as(func() {
		cfg, err := config.Load()
		if err != nil {
			m.Fatal(err)
		}
		*m.env.Config = *cfg
	})
}

// link is ssh from anywhere to m.
type link struct{ *herePC }

func (link) Run(context.Context, string) (transport.Result, error) {
	return transport.Result{}, errors.New("not used")
}
func (link) Forward(context.Context, []transport.Forward) (transport.Tunnel, error) {
	return nil, errors.New("not used")
}

var errCut = &fault.Error{Kind: fault.Unreachable, Msg: "the connection was cut"}

func (l link) Call(ctx context.Context, command string, in io.Reader, out, stderr io.Writer) (int, error) {
	if !l.sys.running {
		return 0, errCut
	}
	raw, err := io.ReadAll(in) // before looking at l: whoever writes it runs at once, and which machine this is depends on the environment
	if err != nil {
		return 0, err
	}
	l.reload()
	call := l.name + " ?"
	images := strings.Contains(command, loadImagesName)
	if images {
		call = l.name + " " + loadImagesName
	}
	for op := range l.env.HubOps {
		if bytes.Contains(raw, []byte(`"`+op+`"`)) {
			call = l.name + " " + op
		}
	}
	l.calls = append(l.calls, call)
	var before, after bool
	if l.fail != nil {
		before, after = l.fail(len(l.calls), call)
	}
	if before {
		return 0, errCut
	}
	answer := out
	if after {
		answer = io.Discard
	}
	if images {
		l.as(func() {
			env := *l.env
			env.Stdin = bytes.NewReader(raw)
			err = loadImages(ctx, &env, nil)
		})
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 1, nil
		}
		if after {
			return 0, errCut
		}
		return 0, nil
	}
	l.as(func() {
		err = hubop.Serve(ctx, bytes.NewReader(raw), answer, stderr, module.HubLookup(l.env, l.env.HubOps))
	})
	l.check()
	if after {
		return 0, errCut
	}
	return 0, err
}

func (l link) Stream(ctx context.Context, _ string) (transport.Stream, error) {
	if !l.sys.running {
		return nil, errCut
	}
	client, server := net.Pipe()
	root := filepath.FromSlash(l.lay().Mailbox)
	go func() {
		rw := proto.Armor(server)
		_ = hub.Serve(ctx, rw, rw, hub.Config{Agent: "test", Caps: []string{mailbox.CapDrop}, Handler: &mailbox.Handler{Store: &mailbox.Store{Root: root}}})
		server.Close()
	}()
	return client, nil
}

// check is what must hold at any moment: one hub at most.
func (h *hereTest) check() {
	hubs := 0
	for _, m := range []*herePC{h.laptop, h.pc} {
		m.as(func() {
			if cfg, err := config.Load(); err == nil && cfg.Role == config.RoleHub {
				hubs++
			}
		})
	}
	h.twoHubs = h.twoHubs || hubs > 1
}

func (h *hereTest) peer(m *herePC) *herePC {
	if m == h.pc {
		return h.laptop
	}
	return h.pc
}

// newHereTest is a laptop that is the hub, with a repo, a project and one item in each box, and a prepared pc.
func newHereTest(t *testing.T) *hereTest {
	t.Helper()
	base := newMoveTest(t)
	h := &hereTest{moveTest: base, dialed: map[string]string{}}
	ops := module.IndexHubOps(mod{}.HubOps())
	build := func(name, home, addr, pub string, env *module.Env, out *bytes.Buffer) *herePC {
		m := &herePC{hereTest: h, name: name, home: home, addr: addr, key: pub, env: env, out: out}
		m.sys = &sshSystem{running: true, firewallSystem: firewallSystem{admitted: []string{"192.0.2.1", "192.0.2.5"}, fakeSystem: fakeSystem{adminResp: "False", files: map[string]string{
			filepath.Join(home, "ProgramData", "ssh", "sshd_config"): "AllowUsers " + name + "\n",
		}}}}
		env.HubOps = ops
		writeTestKey(t, home, pub)
		return m
	}
	h.laptop = build("ana", base.dest.home+"-laptop", "192.0.2.5", keyHub, base.env, base.out)
	// moveTest made its hub in HOME: that one is the laptop
	h.laptop.home = os.Getenv("HOME")
	writeTestKey(t, h.laptop.home, keyHub)
	h.laptop.sys.files[filepath.Join(h.laptop.home, "ProgramData", "ssh", "sshd_config")] = "AllowUsers ana\n"
	out := &bytes.Buffer{}
	h.pc = build("bob", base.dest.home, "192.0.2.1", keyOwn, &module.Env{Config: config.Default(), Stdin: strings.NewReader(""), Stdout: out, Stderr: out}, out)
	for _, m := range []*herePC{h.laptop, h.pc} {
		o := h.peer(m)
		m.sys.files[filepath.Join(m.home, ".ssh", "authorized_keys")] = o.key + "\n"
		if err := os.WriteFile(filepath.Join(m.home, ".ssh", "known_hosts"), []byte(transport.HostKeyName(o.addr, 0)+" "+edPub+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		m.env.Transport = link{o}
		m.env.LayoutFn = func(context.Context) (layout.Layout, error) { return o.lay(), nil }
	}

	oldWork, oldDial, oldAdmin, oldDocker, oldSelf, oldPublish, oldPoll, oldRetry := startMoveWork, moveDial, moveIsAdmin, runDocker, runSelf, publishHubSelf, movePoll, activateRetry
	t.Cleanup(func() {
		startMoveWork, moveDial, moveIsAdmin, runDocker, runSelf, publishHubSelf, movePoll, activateRetry = oldWork, oldDial, oldAdmin, oldDocker, oldSelf, oldPublish, oldPoll, oldRetry
	})
	movePoll, activateRetry = time.Millisecond, 0
	withScanner(t, func(_ context.Context, host string, _ int) (string, error) { return host + " " + edPub, nil })
	moveIsAdmin = func() bool { return true }
	runDocker = func(context.Context, io.Reader, io.Writer, ...string) error { return errors.New("no Docker") }
	runSelf = func(context.Context, *module.Env, []string) error { return errors.New("not expected") }
	publishHubSelf = func(string, string) (string, error) { return "", nil }
	moveDial = func(_ context.Context, _ *module.Env, host, _ string, _ int, key string, _ bool) (*newHub, error) {
		h.dialed[host] = key
		m := h.pc
		if host == h.laptop.addr {
			m = h.laptop
		}
		return &newHub{Transport: link{m}, lay: m.lay(), git: gitx.New(""), keyFile: cmp.Or(key, "/keys/gitsi"), repoURL: func(repos, name string) string { return repos + "/" + name + ".git" }}, nil
	}
	startMoveWork = func() error { // in this process, and whole before the answer: the real one goes on by itself
		hub := h.laptop
		h.laptop.reload()
		if h.laptop.env.Config.Role != config.RoleHub {
			hub = h.pc
		}
		if err := moveWorker(context.Background(), hub.env, nil); err != nil {
			fmt.Fprintln(hub.out, "worker:", err)
		}
		h.check()
		return nil
	}

	fp := func(k string) string { s, _ := Fingerprint(k); return s }
	h.laptop.as(func() {
		err := h.laptop.env.Config.Update(func(c *config.Config) error {
			c.Role, c.Mailbox.Shared, c.Agent.Hosts = config.RoleHub, true, []string{"api.example.com"}
			c.Edges = []config.Edge{{Name: "bob@BOB", Key: fp(keyOwn), Addresses: []string{h.pc.addr}}}
			return nil
		})
		id := h.pc.id()
		reg := machines.Of(h.laptop.env.Config)
		err = errors.Join(err, reg.SetReserve(machines.Machine{ID: id, Name: "bob@BOB"}, machines.Reserve{Reserve: config.Reserve{Host: h.pc.addr, Port: 22}, User: "bob", HostKey: edFP}))
		_, rerr := reg.Rename("bob@BOB", "pc")
		if err = errors.Join(err, rerr); err != nil {
			t.Fatal(err)
		}
		h.commit(h.laptop.lay().Repos, "api", "refs/heads/develop", "one")
		h.project()
		store := &mailbox.Store{Root: filepath.FromSlash(h.laptop.lay().Mailbox)}
		for box, name := range map[mailbox.Box]string{mailbox.Inbox: "for-the-hub", mailbox.Outbox: "for-an-edge"} {
			if _, err := store.Add(box, mailbox.Text, name, strings.NewReader(name)); err != nil {
				t.Fatal(err)
			}
		}
	})
	h.pc.as(func() {
		err := h.pc.env.Config.Update(func(c *config.Config) error {
			c.Role, c.Hub = config.RoleEdge, config.Hub{Host: h.laptop.addr, User: "ana", KeyFile: filepath.Join(h.pc.home, ".ssh", "gitsi_ed25519"), Alias: "gitsi-hub"}
			c.Reserve = config.Reserve{Host: h.pc.addr, Port: 22}
			c.Edges = []config.Edge{{Name: "ana@ANA", Key: fp(keyHub), Addresses: []string{h.laptop.addr}}}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.RemoveAll(filepath.Join(h.pc.home, ".gitsi", "repos")); err != nil {
			t.Fatal(err)
		}
	})
	h.greet(h.pc)
	return h
}

func (m *herePC) id() (id string) {
	m.as(func() {
		var err error
		if id, err = machines.LocalID(); err != nil {
			m.Fatal(err)
		}
	})
	return id
}

// greet is any command of m against its hub: it leaves the hub's layout in its cache.
func (h *hereTest) greet(m *herePC) {
	h.Helper()
	m.reload()
	info := h.peer(m).lay().Info()
	info["os"], info["hub-ops"] = "windows", "1"
	m.as(func() {
		if _, _, err := (&hubview.Resolver{Transport: servedHub{cfg: hub.Config{Agent: "t", Info: info}}, Config: m.env.Config}).Refresh(context.Background()); err != nil {
			h.Fatal(err)
		}
	})
}

func (m *herePC) moveHere(args ...string) (err error) {
	m.out.Reset()
	m.as(func() { err = moveHereCmd(context.Background(), m.env, append([]string{"-yes"}, args...)) })
	h := m.hereTest
	h.check()
	h.laptop.reload()
	h.pc.reload()
	return err
}

// isHub checks that m rules with everything the hub held, and the other one is its edge and reserve.
func (h *hereTest) isHub(m *herePC, term int, commit string) {
	h.Helper()
	o := h.peer(m)
	if m.env.Config.Role != config.RoleHub || m.env.Config.Hub.Host != "" || !m.sys.running {
		h.Fatalf("%s is not the hub: %+v, ssh %v", m.name, m.env.Config, m.sys.running)
	}
	if c := o.env.Config; c.Role != config.RoleEdge || c.Hub.Host != m.addr || c.Hub.User != m.name || c.Reserve.Host != o.addr || !o.sys.running {
		h.Fatalf("%s is not its edge: %+v, ssh %v", o.name, c, o.sys.running)
	}
	lay, old := m.lay(), o.lay()
	if got := h.git("--git-dir", filepath.Join(lay.Repos, "api.git"), "for-each-ref", "--format=%(objectname)", "refs/heads/develop"); got != commit {
		h.Errorf("develop is %s, want %s", got, commit)
	}
	if exists(filepath.FromSlash(old.Repos)) || !exists(filepath.FromSlash(old.Repos)+reserveSuffix) {
		h.Error("a push to the machine that was the hub would still be taken")
	}
	projects, err := devstack.Registered(filepath.Join(lay.Home, "devstack"))
	if err != nil || len(projects) != 1 {
		h.Errorf("projects: %v %v", projects, err)
	}
	if b, err := os.ReadFile(filepath.Join(lay.Home, "devstack", "shop", "folders", "CERTS", "sub", "ca.crt")); err != nil || string(b) != "ca" {
		h.Errorf("the folder of a private value: %q %v", b, err)
	}
	if b, _ := os.ReadFile(filepath.Join(lay.Home, "devstack", "shop", "private", "shop.json")); !strings.Contains(string(b), filepath.ToSlash(lay.Home)+"/devstack/shop/folders/CERTS") {
		h.Errorf("private values: %s", b)
	}
	// the laptop was the hub when they were left, whichever is now
	if l, p := h.waits(h.laptop), h.waits(h.pc); !slices.Equal(l, []string{"for-the-hub"}) || !slices.Equal(p, []string{"for-an-edge"}) {
		h.Errorf("the laptop finds %v in the mailbox, the pc %v", l, p)
	}
	if exists(filepath.FromSlash(old.Mailbox)) {
		h.Error("the machine that was the hub would deliver its mailbox again")
	}
	if !m.env.Config.Mailbox.Shared || !slices.Equal(m.env.Config.Agent.Hosts, []string{"api.example.com"}) {
		h.Errorf("settings of the hub: %+v", m.env.Config)
	}
	m.as(func() {
		if known, err := machines.KnownMandate(); err != nil || known.Term != term || known.Hub.ID != m.id() {
			h.Errorf("mandate of the hub: %+v %v", known, err)
		}
		reserves, err := machines.Of(m.env.Config).Reserves("")
		if err != nil || len(reserves) != 1 || reserves[0].ID != o.id() || reserves[0].Reserve.Host != o.addr || reserves[0].Reserve.HostKey != edFP {
			h.Errorf("it introduces %+v %v", reserves, err)
		}
		if list, _ := machines.Of(m.env.Config).List(); !slices.ContainsFunc(list, func(m machines.Machine) bool { return m.Alias == "pc" }) {
			h.Errorf("the aliases were lost: %+v", list)
		}
	})
	o.as(func() {
		if known, ok := machines.Elsewhere(o.env.Config); !ok || known.Term != term || known.Hub.ID != m.id() {
			h.Errorf("it does not say who is the hub: %+v", known)
		}
	})
	if h.twoHubs {
		h.Error("there were two hubs at once")
	}
}

func (h *hereTest) develop(m *herePC) string {
	return h.git("--git-dir", filepath.Join(m.lay().Repos, "api.git"), "for-each-ref", "--format=%(objectname)", "refs/heads/develop")
}

func TestMoveHereAndBack(t *testing.T) {
	h := newHereTest(t)
	first := h.develop(h.laptop)
	clone := t.TempDir()
	h.git("init", "-q", clone)
	h.git("-C", clone, "remote", "add", "edge", "gitsi-hub:"+h.laptop.lay().Repos+"/api.git")
	h.git("-C", clone, "remote", "add", "folder", filepath.FromSlash(h.laptop.lay().Repos+"/api.git"))
	goes := func(m *herePC, remote, want string) {
		t.Helper()
		m.as(func() {
			if got, err := gitx.New(clone).Out(t.Context(), "remote", "get-url", "--push", remote); err != nil || filepath.ToSlash(got) != want {
				t.Errorf("on %s, %s goes to %q, want %q (%v)", m.name, remote, got, want, err)
			}
		})
	}
	// what this machine had from an earlier time as the hub, and what it has as an edge
	h.write(filepath.Join(h.pc.lay().Repos, "stale.git", "HEAD"), "ref: refs/heads/main")
	h.write(filepath.Join(h.pc.lay().Home, "devstack", "edge-state"), "edge")

	if err := h.pc.moveHere("-dry-run"); err != nil || h.pc.env.Config.Role != config.RoleEdge || h.laptop.env.Config.Role != config.RoleHub || !strings.Contains(h.pc.out.String(), "1 repos, 1 projects") {
		t.Fatalf("%v\n%s", err, h.pc.out)
	}
	if err := h.pc.moveHere(); err != nil {
		t.Fatalf("%v\n%s\n%s", err, h.pc.out, h.laptop.out)
	}
	h.isHub(h.pc, 1, first)
	if exists(filepath.Join(h.pc.lay().Repos, "stale.git")) {
		t.Error("a repo of an earlier time as the hub came back")
	}
	goes(h.pc, "edge", h.pc.lay().Repos+"/api.git")
	goes(h.laptop, "folder", "gitsi-hub:"+h.pc.lay().Repos+"/api.git")
	if b, _ := os.ReadFile(filepath.Join(h.laptop.home, ".ssh", "config")); !strings.Contains(string(b), "HostName "+h.pc.addr) {
		t.Errorf("ssh config: %s", b)
	}

	// work goes on there, with a rewritten branch, and then the hub goes back
	h.pc.as(func() {
		h.git("--git-dir", filepath.Join(h.pc.lay().Repos, "api.git"), "update-ref", "-d", "refs/heads/develop")
		h.commit(h.pc.lay().Repos, "api", "refs/heads/develop", "rewritten")
	})
	second := h.develop(h.pc)
	h.greet(h.laptop)
	if err := h.laptop.moveHere(); err != nil {
		t.Fatalf("%v\n%s\n%s", err, h.laptop.out, h.pc.out)
	}
	h.isHub(h.laptop, 2, second)
	// the history that was rewritten can still be brought back: the audit names its commit
	if got := h.git("--git-dir", filepath.Join(h.laptop.lay().Repos, "api.git"), "cat-file", "-t", first); got != "commit" {
		t.Errorf("the commit of the branch that was rewritten: %q", got)
	}
	if b, _ := os.ReadFile(filepath.Join(h.laptop.home, ".gitsi", "audit.log")); !strings.Contains(string(b), "api refs/heads/develop "+first) {
		t.Errorf("audit: %s", b)
	}
	if b, _ := os.ReadFile(filepath.Join(h.pc.lay().Home, "devstack", "edge-state")); string(b) != "edge" {
		t.Error("what the edge had did not come back")
	}
	goes(h.laptop, "folder", h.laptop.lay().Repos+"/api.git")
	goes(h.pc, "edge", "gitsi-hub:"+h.laptop.lay().Repos+"/api.git")
}

// An edge paired with a key of its own keeps it as the hub: it is the one the machine that was the hub admits.
func TestTheNewHubKeepsItsKey(t *testing.T) {
	h := newHereTest(t)
	key := filepath.Join(h.pc.home, "keys", "work")
	h.write(key, "private")
	h.write(key+".pub", keyOwn+"\n")
	writeTestKey(t, h.pc.home, keyA) // the usual one is another, which nobody admits
	h.pc.as(func() {
		if err := h.pc.env.Config.Update(func(c *config.Config) error { c.Hub.KeyFile, c.Hub.PrevKeyFile = key, key+".old"; return nil }); err != nil {
			t.Fatal(err)
		}
	})
	h.greet(h.pc)
	if err := h.pc.moveHere(); err != nil {
		t.Fatalf("%v\n%s", err, h.laptop.out)
	}
	h.greet(h.laptop)
	if err := h.laptop.moveHere(); err != nil {
		t.Fatalf("%v\n%s", err, h.pc.out)
	}
	h.isHub(h.laptop, 2, h.develop(h.laptop))
	if got := h.dialed[h.laptop.addr]; got != key {
		t.Errorf("the new hub logged in with %q, want %q", got, key)
	}
	if got := h.pc.env.Config.Hub.KeyFile; got != key {
		t.Errorf("an edge again, it uses %q, want %q", got, key)
	}
	if got := h.pc.env.Config.Hub.PrevKeyFile; got != key+".old" {
		t.Errorf("the key to retire = %q", got)
	}
}

// The machine that becomes the hub knows the addresses of the one that was, for when that one is the hub again.
func TestTheNewHubKeepsTheAddressesOfTheOther(t *testing.T) {
	h := newHereTest(t)
	want := []string{h.laptop.addr, "198.51.100.5"}
	h.pc.as(func() {
		if err := h.pc.env.Config.Update(func(c *config.Config) error { c.Hub.Addresses = want; return nil }); err != nil {
			t.Fatal(err)
		}
	})
	for _, m := range []*herePC{h.pc, h.laptop} {
		h.greet(m)
		if err := m.moveHere(); err != nil {
			t.Fatalf("%v\n%s", err, h.peer(m).out)
		}
	}
	if got := h.pc.env.Config.Hub.Addresses; !slices.Equal(got, want) {
		t.Fatalf("addresses = %v, want %v", got, want)
	}
}

func TestMoveHereCutAtEveryStep(t *testing.T)   { cutMoveHere(t, false) }
func TestMoveHereLosesEveryAnswer(t *testing.T) { cutMoveHere(t, true) }

// cutMoveHere cuts the move at every operation between the two machines: before it is done or, with lost, after it, when only the
// answer is lost.
func cutMoveHere(t *testing.T, lost bool) {
	h := newHereTest(t)
	h.stack()
	if err := h.pc.moveHere(); err != nil {
		t.Fatalf("%v\n%s\n%s", err, h.pc.out, h.laptop.out)
	}
	total := len(h.calls)
	t.Logf("operations: %v", h.calls)
	for n := 1; n <= total; n++ {
		op := h.calls[n-1]
		if lost && (strings.HasSuffix(op, moveStateOp) || strings.HasSuffix(op, reserveAdmittedOp)) {
			continue // it only reads: losing the answer is the same as not asking
		}
		t.Run(strconv.Itoa(n), func(t *testing.T) { // without op in the name: it would be in the paths of the test
			t.Log(op)
			h := newHereTest(t)
			d := h.stack()
			want := h.develop(h.laptop)
			h.fail = func(i int, _ string) (bool, bool) { return i == n && !lost, i == n && lost }
			err := h.pc.moveHere()
			h.fail = nil
			if !h.laptop.sys.running || h.twoHubs {
				t.Fatalf("ssh of the laptop %v, two hubs %v", h.laptop.sys.running, h.twoHubs)
			}
			if h.pc.env.Config.Role != config.RoleHub {
				if h.laptop.env.Config.Role != config.RoleHub || err == nil {
					t.Fatalf("no hub, or no error: %v", err)
				}
				if h.develop(h.laptop) != want {
					t.Fatal("the hub is not as it was")
				}
				if len(d.running[h.laptop.home]) == 0 {
					t.Fatal("the stack of the hub was stopped")
				}
				if err := h.pc.moveHere(); err != nil {
					t.Fatalf("running it again: %v\n%s", err, h.laptop.out)
				}
			}
			h.isHub(h.pc, 1, want)
			if len(d.running[h.laptop.home]) != 0 || len(d.ups) != 1 && !strings.Contains(h.pc.out.String(), "start its devstack: gitsi devstack up --project shop") {
				t.Errorf("the stack: %v, %v\n%s", d.running, d.ups, h.pc.out)
			}
		})
	}
}

// The hub handed over and could not tell: the other machine finds out by asking it.
func TestMoveHereFinishesWhenTheOtherMachineWasNotTold(t *testing.T) {
	h := newHereTest(t)
	want := h.develop(h.laptop)
	h.fail = func(_ int, call string) (bool, bool) { return strings.HasSuffix(call, moveActivateOp), false }
	if err := h.pc.moveHere(); err != nil {
		t.Fatalf("%v\n%s", err, h.laptop.out)
	}
	h.isHub(h.pc, 1, want)
}

func TestMoveHereRefusesWithoutChangingAnything(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		prepare    func(*hereTest)
	}{
		{"not prepared", "not prepared to be the hub", func(h *hereTest) {
			h.pc.as(func() {
				_ = h.pc.env.Config.Update(func(c *config.Config) error { c.Reserve = config.Reserve{}; return nil })
			})
		}},
		{"an edge that would not get in", "ana@ANA would not get in here", func(h *hereTest) {
			h.pc.as(func() { _ = h.pc.env.Config.Update(func(c *config.Config) error { c.Edges = nil; return nil }) })
		}},
		{"an edge that would not get in from its new address", "carl@PC3 would not get in here from 203.0.113.9", func(h *hereTest) {
			fp, _ := Fingerprint(keyA)
			for m, addresses := range map[*herePC][]string{h.laptop: {"203.0.113.8", "203.0.113.9"}, h.pc: {"203.0.113.8"}} {
				m.sys.files[filepath.Join(m.home, ".ssh", "authorized_keys")] += keyA + "\n"
				m.as(func() {
					_ = m.env.Config.Update(func(c *config.Config) error {
						c.Edges = append(c.Edges, config.Edge{Name: "carl@PC3", Key: fp, Addresses: addresses})
						return nil
					})
				})
			}
		}},
		{"an edge the hub removed", "no longer admits carl@GONE", func(h *hereTest) {
			h.pc.as(func() {
				_ = h.pc.env.Config.Update(func(c *config.Config) error {
					c.Edges = append(c.Edges, config.Edge{Name: "carl@GONE", Key: "SHA256:x"})
					return nil
				})
			})
		}},
		{"an old edge", "carl@OLD", func(h *hereTest) {
			h.laptop.as(func() {
				_ = h.laptop.env.Config.Update(func(c *config.Config) error {
					c.Edges = append(c.Edges, config.Edge{Name: "carl@OLD", Key: "SHA256:x"})
					return nil
				})
			})
		}},
		{"an old edge beside a key without its machine's name", "follow the hub: carl@OLD.", func(h *hereTest) {
			h.laptop.as(func() {
				_ = h.laptop.env.Config.Update(func(c *config.Config) error {
					c.Edges = append(c.Edges, config.Edge{Name: "gitsi", Key: "SHA256:y"}, config.Edge{Name: "carl@OLD", Key: "SHA256:x"})
					return nil
				})
			})
		}},
		{"a command in progress", "mvn install", func(h *hereTest) { h.laptop.sessions = "powershell.exe -c mvn install\r\n" }},
		{"the stack is up and there is no Docker here", "Start Docker there", func(h *hereTest) { h.stack().off[h.pc.home] = true }},
		{"its docker is the hub's", "docker context use", func(h *hereTest) { h.stack().remote = map[string]bool{h.pc.home: true} }},
		{"the hub's docker is another one's", "docker context use", func(h *hereTest) { h.stack().remote = map[string]bool{h.laptop.home: true} }},
		{"without administrator rights", "not an administrator", func(*hereTest) { moveIsAdmin = func() bool { return false } }},
		{"a machine the hub does not know", "does not know that machine", func(h *hereTest) {
			h.laptop.as(func() { _ = machines.Of(h.laptop.env.Config).Forget("pc") })
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHereTest(t)
			tc.prepare(h)
			err := h.pc.moveHere()
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("%v", err)
			}
			if h.pc.env.Config.Role != config.RoleEdge || h.laptop.env.Config.Role != config.RoleHub || !h.laptop.sys.running || slices.ContainsFunc(h.laptop.sys.scripts, func(s string) bool { return strings.Contains(s, "Stop-Service") }) {
				t.Fatal("something changed")
			}
		})
	}
}

// The scripts that look at the SSH sessions are real PowerShell: the one that reads runs here, and the one that closes is only parsed.
func TestSSHSessionScriptsAreValidPowerShell(t *testing.T) {
	onlyWindows(t)
	sys := realSystem{out: io.Discard}
	if out, err := sys.PowerShell(t.Context(), sshSessions+listCommands); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	for _, s := range []string{closeForMove(1234), reopenSSH} {
		if out, err := sys.PowerShell(t.Context(), "$ErrorActionPreference = 'Stop'; $null = [scriptblock]::Create('"+strings.ReplaceAll(s, "'", "''")+"')"); err != nil {
			t.Fatalf("%v %s", err, out)
		}
	}
}

// What the hub sees running in its sessions: what the user asked for, and not what gitsi asks for by itself.
func TestListCommandsTellsTheUsersFromGitsis(t *testing.T) {
	onlyWindows(t)
	const exe = "C:/Users/ana/.gitsi/gitsi.exe"
	lines := []string{
		`"C:\Windows\System32\WindowsPowerShell\v1.0\powershell.exe" -c "try { $gitsiRun = [IO.File]::Open('C:/Users/ana/.gitsi/work/x.lock', 'OpenOrCreate') } catch { exit 1 }; mvn verify"`,
		`powershell.exe -c "gitsi devstack up"`,
		`powershell.exe -c "` + transport.Invoke("windows", exe, "serve --stdio") + `"`,
		`powershell.exe -c "` + transport.Invoke("windows", exe, "__hub") + `"`,
		`powershell.exe -c "$h = 'C:/Users/ana/.gitsi'; & (Join-Path $h 'gitsi.exe') serve --stdio"`,
		`powershell.exe -c "& gitsi serve --stdio"`,
	}
	script := "$script:in = @(\n"
	for _, line := range lines {
		script += "[pscustomobject]@{Name='powershell.exe'; CommandLine='" + strings.ReplaceAll(line, "'", "''") + "'}\n"
	}
	out, err := realSystem{out: io.Discard}.PowerShell(t.Context(), script+")\n"+listCommands)
	if got := strings.Count(strings.TrimSpace(out), "\n") + 1; err != nil || got != 2 || !strings.Contains(out, "mvn verify") || !strings.Contains(out, "devstack up") {
		t.Fatalf("%v\n%s", err, out)
	}
}

// The check is one more process of a session, which gitsi started: it is not a command of the user's.
func TestTheHubDoesNotFindItsOwnCheck(t *testing.T) {
	onlyWindows(t)
	const servers = "$_.Name -in 'sshd.exe','sshd-session.exe','sshd-auth.exe'"
	script := strings.Replace(sshSessions, servers, fmt.Sprintf("$_.ProcessId -eq %d", os.Getpid()), 1) + listCommands // this test is sshd
	if out, err := (realSystem{out: io.Discard}).PowerShell(t.Context(), script); err != nil || strings.TrimSpace(out) != "" {
		t.Errorf("an idle hub runs %q (%v)", out, err)
	}
	user := winps.Command(t.Context(), "-NoProfile", "-Command", "Start-Sleep 300")
	procx.Background(user)
	if err := user.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = user.Process.Kill(); _ = user.Wait() })
	if out, err := (realSystem{out: io.Discard}).PowerShell(t.Context(), script); err != nil || strings.Count(strings.TrimSpace(out), "\n") != 0 || !strings.Contains(out, "Start-Sleep 300") {
		t.Errorf("with a command of the user's it runs %q (%v)", out, err)
	}
}

// Whoever asks how the move goes takes the worker's lock for a moment, also just when the worker starts.
func TestTheMoveStartsWhileItIsAskedAbout(t *testing.T) {
	h := newHereTest(t)
	want, work := h.develop(h.laptop), startMoveWork
	startMoveWork = func() error {
		file, err := moveRecord()
		if err != nil {
			return err
		}
		release, err := fsx.Lock(file+".lock", 0)
		if err != nil {
			return err
		}
		time.AfterFunc(200*time.Millisecond, release)
		return work()
	}
	if err := h.pc.moveHere(); err != nil {
		t.Fatalf("%v\n%s", err, h.laptop.out)
	}
	h.isHub(h.pc, 1, want)
}

func TestMoveHereRefusesWhileTheHubWorks(t *testing.T) {
	h := newHereTest(t)
	job := filepath.Join(filepath.FromSlash(h.laptop.lay().Jobs), "0a0b0c0d", "running")
	h.write(job, "")
	for want, hold := range map[string]func() (func(), error){
		"job 0a0b0c0d is still running": func() (func(), error) { return fsx.Lock(job, 0) },
		"another operation is deploying shop": func() (func(), error) {
			return devstack.LockProject(filepath.Join(h.laptop.lay().Home, "devstack", "shop"))
		},
	} {
		release, err := hold()
		if err != nil {
			t.Fatal(err)
		}
		err = h.pc.moveHere()
		release()
		if err == nil || !strings.Contains(err.Error(), want) || h.laptop.env.Config.Role != config.RoleHub {
			t.Errorf("%s: %v", want, err)
		}
	}
}

// The items keep their numbers, so the new hub must not give those numbers again.
func TestMoveHereKeepsMailboxNumbersUnique(t *testing.T) {
	h := newHereTest(t)
	h.write(filepath.Join(filepath.FromSlash(h.laptop.lay().Mailbox), ".seq"), "40\n")
	if _, err := (&mailbox.Store{Root: filepath.FromSlash(h.laptop.lay().Mailbox)}).Add(mailbox.Inbox, mailbox.Text, "numbered", strings.NewReader("x")); err != nil {
		t.Fatal(err)
	}
	if err := h.pc.moveHere(); err != nil {
		t.Fatal(err)
	}
	it, err := (&mailbox.Store{Root: filepath.FromSlash(h.pc.lay().Mailbox)}).Add(mailbox.Inbox, mailbox.Text, "new", strings.NewReader("y"))
	if err != nil || it.N <= 41 {
		t.Fatalf("the new item has number %d (%v), and the moved one 41", it.N, err)
	}
}

// What waits in the mailbox goes in the last copy, with the hub closed: that it does not fit is known before.
func TestMoveHereRefusesAMailboxThatDoesNotFitBeforeClosing(t *testing.T) {
	h := newHereTest(t)
	limit := moveLimit
	t.Cleanup(func() { moveLimit = limit })
	moveLimit = 64 << 10
	if _, err := (&mailbox.Store{Root: filepath.FromSlash(h.laptop.lay().Mailbox)}).Add(mailbox.Inbox, mailbox.Text, "big", strings.NewReader(strings.Repeat("x", 65<<10))); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"-dry-run"}, {}} {
		if err := h.pc.moveHere(args...); err == nil || !strings.Contains(err.Error(), "mailbox") {
			t.Errorf("%v: %v", args, err)
		}
	}
	if h.laptop.env.Config.Role != config.RoleHub || slices.ContainsFunc(h.laptop.sys.scripts, func(s string) bool { return strings.Contains(s, "Stop-Service") }) {
		t.Error("the hub was closed")
	}
}

// A hub that gitsi 4.x prepared has no record of whom it lets in. It notes it as it hands over, so it can be the hub again.
func TestAHubWithoutItsEdgesOnRecordCanComeBack(t *testing.T) {
	h := newHereTest(t)
	file := filepath.Join(h.laptop.home, ".ssh", "authorized_keys")
	h.laptop.sys.files[file] += keyHub + "\n" + keyA + "\n" // its own key, from when it was an edge, and one nobody named
	h.laptop.as(func() {
		if err := h.laptop.env.Config.Update(func(c *config.Config) error { c.Edges = nil; return nil }); err != nil {
			t.Fatal(err)
		}
	})
	fp, _ := Fingerprint(keyA)
	h.pc.as(func() { // what setup hub -reserve leaves
		h.pc.sys.files[filepath.Join(h.pc.home, ".ssh", "authorized_keys")] += keyA + "\n"
		if err := h.pc.env.Config.Update(func(c *config.Config) error {
			c.Edges = append(c.Edges, config.Edge{Name: "gitsi", Key: fp, Addresses: h.laptop.sys.admitted})
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	})
	if err := h.pc.moveHere(); err != nil {
		t.Fatalf("%v\n%s", err, h.laptop.out)
	}
	h.greet(h.laptop)
	if err := h.laptop.moveHere(); err != nil {
		t.Fatalf("going back: %v\n%s", err, h.pc.out)
	}
	h.isHub(h.laptop, 2, h.develop(h.laptop))
}

// clip.auto belongs to each machine: who copied on the hub and pasted on the edges is told that the new hub does not send by itself.
func TestMoveHereSaysThatTheNewHubDoesNotSendEveryCopy(t *testing.T) {
	for _, tc := range []struct{ hub, here, told bool }{{true, false, true}, {true, true, false}, {false, false, false}} {
		h := newHereTest(t)
		for m, on := range map[*herePC]bool{h.laptop: tc.hub, h.pc: tc.here} {
			m.as(func() {
				if err := m.env.Config.Update(func(c *config.Config) error { c.Clip.Auto = on; return nil }); err != nil {
					t.Fatal(err)
				}
			})
		}
		if err := h.pc.moveHere(); err != nil {
			t.Fatalf("%v\n%s", err, h.laptop.out)
		}
		if got := strings.Contains(h.pc.out.String(), "Send every copy"); got != tc.told {
			t.Errorf("%+v: told %v\n%s", tc, got, h.pc.out)
		}
	}
}

// The clones of an edge paired with an alias of its own name it: it is the same after being the hub.
func TestTheNewHubKeepsItsAlias(t *testing.T) {
	h := newHereTest(t)
	h.pc.as(func() {
		if err := h.pc.env.Config.Update(func(c *config.Config) error { c.Hub.Alias = "work-hub"; return nil }); err != nil {
			t.Fatal(err)
		}
	})
	url := "work-hub:" + h.laptop.lay().Repos + "/api.git"
	goes := func(want string) {
		t.Helper()
		h.pc.as(func() {
			if got, err := gitx.New("").Out(t.Context(), "ls-remote", "--get-url", url); err != nil || got != want {
				t.Errorf("a clone goes to %q, want %q (%v)", got, want, err)
			}
		})
	}
	for _, m := range []*herePC{h.pc, h.laptop} {
		h.greet(m)
		if err := m.moveHere(); err != nil {
			t.Fatalf("%v\n%s", err, h.peer(m).out)
		}
		if m == h.pc {
			goes(h.pc.lay().Repos + "/api.git")
		}
	}
	goes(url)
	if b, _ := os.ReadFile(filepath.Join(h.pc.home, ".ssh", "config")); !strings.Contains(string(b), "Host work-hub") {
		t.Errorf("ssh config: %s", b)
	}
}

// Git's configuration is in use when the hub changes machine: the clones of both follow it with a later command.
func TestTheClonesOfBothMachinesFollowLater(t *testing.T) {
	h := newHereTest(t)
	old, now := h.laptop.lay().Repos, h.pc.lay().Repos
	for _, m := range []*herePC{h.laptop, h.pc} {
		h.write(filepath.Join(m.home, "gitconfig.lock"), "")
	}
	if err := h.pc.moveHere(); err != nil {
		t.Fatalf("%v\n%s", err, h.laptop.out)
	}
	for m, url := range map[*herePC][2]string{h.laptop: {old + "/api.git", "gitsi-hub:" + now + "/api.git"}, h.pc: {"gitsi-hub:" + old + "/api.git", now + "/api.git"}} {
		m.as(func() {
			record, before := filepath.Join(m.home, ".gitsi", "follow.json"), time.Now().Add(-2*time.Minute)
			if err := errors.Join(os.Remove(filepath.Join(m.home, "gitconfig.lock")), os.Chtimes(record, before, before)); err != nil {
				t.Fatalf("%s has nothing to end: %v", m.name, err)
			}
			FinishFollowing(t.Context(), m.env.Config)
			if got, err := gitx.New("").Out(t.Context(), "ls-remote", "--get-url", url[0]); err != nil || got != url[1] {
				t.Errorf("on %s a clone goes to %q, want %q (%v)", m.name, got, url[1], err)
			}
			if exists(record) {
				t.Errorf("on %s it stays as not done", m.name)
			}
		})
	}
}

// The machine that was the hub knows at once which others may become it: the new one may be lost before it says so.
func TestTheEarlierHubKnowsTheReserves(t *testing.T) {
	h := newHereTest(t)
	other := machines.Machine{ID: strings.Repeat("c", 32), Name: "carl@CARL"}
	how := machines.Reserve{Reserve: config.Reserve{Host: "192.0.2.9", Port: 22}, User: "carl", HostKey: edFP}
	h.laptop.as(func() {
		if err := machines.Of(h.laptop.env.Config).SetReserve(other, how); err != nil {
			t.Fatal(err)
		}
		w := &hubMove{env: h.laptop.env, p: moveProgress{To: machines.Machine{ID: h.pc.id(), Name: "bob@BOB", Reserve: machines.Reserve{Reserve: config.Reserve{Host: h.pc.addr, Port: 22}, User: "bob", HostKey: edFP}}}, hub: &newHub{}}
		if err := w.demote(t.Context(), config.Reserve{}); err != nil {
			t.Fatal(err)
		}
		if list, err := machines.KnownReserves(); err != nil || !slices.ContainsFunc(list, func(m machines.Machine) bool { return m.ID == other.ID && m.Reserve == how }) {
			t.Errorf("it knows %+v %v", list, err)
		}
	})
}
