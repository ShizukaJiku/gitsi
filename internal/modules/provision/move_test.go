package provision

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/bridge"
	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/devstack"
	"github.com/ShizukaJiku/gitsi/internal/gitx"
	"github.com/ShizukaJiku/gitsi/internal/hub"
	"github.com/ShizukaJiku/gitsi/internal/hubop"
	"github.com/ShizukaJiku/gitsi/internal/layout"
	"github.com/ShizukaJiku/gitsi/internal/mailbox"
	"github.com/ShizukaJiku/gitsi/internal/module"
	"github.com/ShizukaJiku/gitsi/internal/proto"
	"github.com/ShizukaJiku/gitsi/internal/transport"
)

// otherHub is the new hub behind a fake transport: the real operations and mailbox, on another home.
type otherHub struct {
	t      *testing.T
	home   string
	cfg    *config.Config
	lay    layout.Layout
	failOp string // this operation fails, as when the connection is cut
}

func (*otherHub) Run(context.Context, string) (transport.Result, error) {
	return transport.Result{}, errors.New("not used")
}

func (*otherHub) Forward(context.Context, []transport.Forward) (transport.Tunnel, error) {
	return nil, errors.New("not used")
}

// as runs fn with the new hub's account.
func (h *otherHub) as(fn func()) {
	saved := map[string]string{}
	for _, k := range []string{"HOME", "USERPROFILE"} {
		saved[k] = os.Getenv(k)
		os.Setenv(k, h.home)
	}
	defer func() {
		for k, v := range saved {
			os.Setenv(k, v)
		}
	}()
	fn()
}

func (h *otherHub) Call(ctx context.Context, _ string, stdin io.Reader, stdout, stderr io.Writer) (code int, err error) {
	ops := module.IndexHubOps(mod{}.HubOps())
	env := &module.Env{Config: h.cfg, Stdout: io.Discard, Stderr: io.Discard}
	h.as(func() {
		err = hubop.Serve(ctx, stdin, stdout, stderr, func(name string) (hubop.Handler, error) {
			if name == h.failOp {
				return nil, errors.New("cut")
			}
			if name == bridge.EnsureOp { // the repo module's
				return func(ctx context.Context, raw json.RawMessage, _ func(hubop.Event)) (any, error) {
					var a bridge.EnsureArgs
					if err := hubop.Args(raw, &a); err != nil {
						return nil, err
					}
					_, err := gitx.New("").Out(ctx, "init", "--bare", "--quiet", "-b", a.Branch, filepath.Join(h.lay.Repos, a.Name+".git"))
					return bridge.EnsureResult{}, err
				}, nil
			}
			return func(ctx context.Context, raw json.RawMessage, emit func(hubop.Event)) (any, error) {
				return ops[name].Run(ctx, env, raw, emit)
			}, nil
		})
	})
	return 0, err
}

func (h *otherHub) Stream(ctx context.Context, _ string) (transport.Stream, error) {
	client, server := net.Pipe()
	go func() {
		rw := proto.Armor(server)
		_ = hub.Serve(ctx, rw, rw, hub.Config{Agent: "test", Caps: []string{mailbox.CapDrop},
			Handler: &mailbox.Handler{Store: &mailbox.Store{Root: filepath.FromSlash(h.lay.Mailbox)}}})
		server.Close()
	}()
	return client, nil
}

type moveTest struct {
	*testing.T
	env  *module.Env
	out  *bytes.Buffer
	lay  layout.Layout
	dest *otherHub
	hub  *newHub
}

func newMoveTest(t *testing.T) *moveTest {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	here, there := t.TempDir(), t.TempDir()
	t.Setenv("HOME", here)
	t.Setenv("USERPROFILE", here)
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(here, "none"))
	for _, k := range []string{"GITSI_DEVSTACK_HOME", "GITSI_GATEWAY_DIR", "JDK_99"} {
		t.Setenv(k, "")
	}
	cfg := config.Default()
	cfg.Role = config.RoleHub
	out := &bytes.Buffer{}
	m := &moveTest{T: t, out: out, lay: layout.ForHub(cfg, here), env: &module.Env{Config: cfg, Stdin: strings.NewReader(""), Stdout: out, Stderr: out}}
	theirs := config.Default()
	theirs.Role = config.RoleHub
	m.dest = &otherHub{t: t, home: there, cfg: theirs, lay: layout.ForHub(theirs, there)}
	m.dest.as(func() {
		if err := theirs.Update(func(c *config.Config) error { c.Role = config.RoleHub; return nil }); err != nil {
			t.Fatal(err)
		}
	})
	m.hub = &newHub{Transport: m.dest, lay: m.dest.lay, git: gitx.New(""), repos: m.dest.lay.Repos, repoURL: func(repos, name string) string { return repos + "/" + name + ".git" }}
	for _, dir := range []string{m.lay.Home, m.dest.lay.Home} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return m
}

func (m *moveTest) git(args ...string) string {
	m.Helper()
	out, err := gitx.New("").Out(context.Background(), append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com"}, args...)...)
	if err != nil {
		m.Fatal(err)
	}
	return out
}

// commit adds a commit to a ref of a bare repo and returns it.
func (m *moveTest) commit(repos, name, ref, message string) string {
	m.Helper()
	bare := filepath.Join(repos, name+".git")
	if !exists(bare) {
		m.git("init", "--bare", "--quiet", "-b", "develop", bare)
	}
	const emptyTree = "4b825dc642cb6eb9a060e54bf8d69288fbee4904"
	m.git("--git-dir", bare, "hash-object", "-t", "tree", "-w", os.DevNull)
	args := []string{"--git-dir", bare, "commit-tree", emptyTree, "-m", message}
	if parent := m.git("--git-dir", bare, "for-each-ref", "--format=%(objectname)", ref); parent != "" {
		args = append(args, "-p", parent)
	}
	id := m.git(args...)
	m.git("--git-dir", bare, "update-ref", ref, id)
	return id
}

func (m *moveTest) write(path, content string) {
	m.Helper()
	if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o700), os.WriteFile(path, []byte(content), 0o600)); err != nil {
		m.Fatal(err)
	}
}

// project registers a project whose private values name a folder of this machine, and returns that folder.
func (m *moveTest) project() string {
	m.Helper()
	data := filepath.Join(m.TempDir(), "certs")
	m.write(filepath.Join(data, "sub", "ca.crt"), "ca")
	m.write(filepath.Join(data, ".git", "config"), "not project data")
	manifest := devstack.Manifest{Version: 1, Project: "shop", Mode: "hub",
		Components:   map[string]devstack.Component{"app": {Kind: "virtual"}},
		Selections:   map[string][]string{"default": {"app"}},
		Environments: map[string]devstack.Environment{"dev": {Private: "private/shop.json"}, "local": {Private: "private/shop.json"}},
	}
	document, err := json.Marshal(map[string]devstack.Manifest{"x-devstack": manifest})
	if err != nil {
		m.Fatal(err)
	}
	source := filepath.Join(m.TempDir(), "devstack.yml")
	m.write(source, string(document))
	work := filepath.Join(m.lay.Home, "devstack", "shop")
	if err := os.MkdirAll(work, 0o700); err != nil {
		m.Fatal(err)
	}
	if _, err := devstack.RegisterProject(work, source, manifest); err != nil {
		m.Fatal(err)
	}
	values, _ := json.Marshal(map[string]string{"TOKEN": "s3cret", "CERTS": data, "SAME": data, "INSIDE": "/etc/app"})
	m.write(filepath.Join(work, "private", "shop.json"), string(values))
	return data
}

func (m *moveTest) move(dry, yes bool) error {
	m.out.Reset()
	return moveTo(context.Background(), m.env, m.hub, dry, yes)
}

func (m *moveTest) theirs(rel string) string {
	b, err := os.ReadFile(filepath.Join(m.dest.lay.Home, filepath.FromSlash(rel)))
	if err != nil {
		m.Helper()
		m.Fatal(err)
	}
	return string(b)
}

func (m *moveTest) theirRef(name, ref string) string {
	return m.git("--git-dir", filepath.Join(m.dest.lay.Repos, name+".git"), "for-each-ref", "--format=%(objectname)", ref)
}

func TestMoveCopiesWhatTheHubHoldsAndOnlyOnce(t *testing.T) {
	m := newMoveTest(t)
	branch := m.commit(m.lay.Repos, "api", "refs/heads/develop", "one")
	mirror := m.commit(m.lay.Repos, "api", "refs/gitsi/mirror/develop", "origin")
	m.git("init", "--bare", "--quiet", filepath.Join(m.lay.Repos, "empty.git"))
	data := m.project()
	private := filepath.Join(m.lay.Home, "devstack", "shop", "private", "shop.json")
	before, _ := os.ReadFile(private)
	m.write(filepath.Join(m.lay.Home, "gateway", "proxy-ca", "ca.cer"), "company")
	m.env.Config.Agent.Hosts = []string{"api.example.com"}

	if err := m.move(true, false); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"PRIVATE values (private/shop.json)", "CERTS  " + data, "Nothing was copied"} {
		if !strings.Contains(m.out.String(), want) {
			t.Errorf("missing %q:\n%s", want, m.out)
		}
	}
	if strings.Contains(m.out.String(), "s3cret") {
		t.Error("a private value must never be shown")
	}
	if err := m.move(false, false); err == nil || !strings.Contains(err.Error(), "cancelled") {
		t.Fatalf("without a yes: %v", err)
	}
	if exists(m.dest.lay.Repos) || exists(filepath.Join(m.dest.lay.Home, "devstack")) {
		t.Fatal("something was copied without a yes")
	}

	if err := m.move(false, true); err != nil {
		t.Fatalf("%v\n%s", err, m.out)
	}
	if m.theirRef("api", "refs/heads/develop") != branch || m.theirRef("api", "refs/gitsi/mirror/develop") != mirror || !exists(filepath.Join(m.dest.lay.Repos, "empty.git")) {
		t.Error("the repos are not the same there")
	}
	var values map[string]string
	if err := json.Unmarshal([]byte(m.theirs("devstack/shop/private/shop.json")), &values); err != nil {
		t.Fatal(err)
	}
	folder := m.dest.lay.Home + "/devstack/shop/folders/CERTS"
	if want := map[string]string{"TOKEN": "s3cret", "CERTS": folder, "SAME": folder, "INSIDE": "/etc/app"}; !maps.Equal(values, want) {
		t.Errorf("values = %v, want %v", values, want)
	}
	if m.theirs("devstack/shop/folders/CERTS/sub/ca.crt") != "ca" || exists(filepath.Join(folder, ".git")) || m.theirs("gateway/proxy-ca/ca.cer") != "company" {
		t.Error("the files are not the expected ones there")
	}
	if _, dir, err := devstack.RegisteredProject(filepath.Join(m.dest.lay.Home, "devstack", "shop"), ""); err != nil || !exists(filepath.Join(dir, "devstack.yml")) {
		t.Errorf("the project is not registered there: %v", err)
	}
	if !slices.Equal(m.dest.cfg.Agent.Hosts, []string{"api.example.com"}) {
		t.Errorf("agent hosts = %v", m.dest.cfg.Agent.Hosts)
	}
	if items, _ := (&mailbox.Store{Root: m.dest.lay.Mailbox}).List(mailbox.Inbox); len(items) != 0 {
		t.Errorf("the private values stayed in the mailbox: %v", items)
	}
	// this hub keeps its own values, and a second run has nothing to do
	if after, _ := os.ReadFile(private); len(before) == 0 || string(after) != string(before) || m.env.Config.Role != config.RoleHub {
		t.Error("this hub changed")
	}
	if err := m.move(false, false); err != nil || !strings.Contains(m.out.String(), "already holds all of it") {
		t.Fatalf("%v\n%s", err, m.out)
	}
}

// Work done on the new hub is never overwritten: a branch stays, a file is set aside, and a newer mirror is not a failure.
func TestMoveKeepsWhatChangedOnTheNewHub(t *testing.T) {
	m := newMoveTest(t)
	m.commit(m.lay.Repos, "api", "refs/heads/develop", "one")
	m.commit(m.lay.Repos, "web", "refs/gitsi/mirror/develop", "origin")
	m.project()
	if err := m.move(false, true); err != nil {
		t.Fatalf("%v\n%s", err, m.out)
	}

	newer := m.commit(m.dest.lay.Repos, "web", "refs/gitsi/mirror/develop", "newer origin")
	m.write(filepath.Join(m.dest.lay.Home, "devstack", "shop", "private", "shop.json"), `{"TOKEN":"edited there"}`)
	if err := m.move(false, true); err != nil {
		t.Fatalf("%v\n%s", err, m.out)
	}
	if m.theirRef("web", "refs/gitsi/mirror/develop") != newer || !strings.Contains(m.out.String(), "keeps its own mirrors of origin in: web") {
		t.Errorf("the newer mirror must stay:\n%s", m.out)
	}
	aside, _ := filepath.Glob(filepath.Join(m.dest.lay.Home, "before-move", "*", "devstack", "shop", "private", "shop.json"))
	if len(aside) != 1 || !strings.Contains(m.theirs("devstack/shop/private/shop.json"), "s3cret") {
		t.Fatalf("set aside: %v", aside)
	}
	if raw, _ := os.ReadFile(aside[0]); !strings.Contains(string(raw), "edited there") {
		t.Errorf("set aside: %s", raw)
	}

	theirs := m.commit(m.dest.lay.Repos, "api", "refs/heads/develop", "work done there")
	m.commit(m.lay.Repos, "api", "refs/heads/develop", "work done here")
	err := m.move(false, true)
	if err == nil || !strings.Contains(err.Error(), "repo api: some branches or tags are different there") {
		t.Fatalf("%v", err)
	}
	if m.theirRef("api", "refs/heads/develop") != theirs {
		t.Fatal("the branch of the new hub was overwritten")
	}
}

func TestMoveGoesOnAfterACut(t *testing.T) {
	m := newMoveTest(t)
	m.commit(m.lay.Repos, "api", "refs/heads/develop", "one")
	m.project()
	m.dest.failOp = moveInstallOp
	if err := m.move(false, true); err == nil || !strings.Contains(err.Error(), "running the same command again goes on") {
		t.Fatalf("%v", err)
	}
	m.dest.failOp = ""
	if err := m.move(false, true); err != nil {
		t.Fatalf("%v\n%s", err, m.out)
	}
	if !strings.Contains(m.out.String(), "repos        1, of which 0 to copy") {
		t.Errorf("the repo was already there:\n%s", m.out)
	}
}

func TestMoveInstallRejectsWhatGitsiDoesNotMove(t *testing.T) {
	m := newMoveTest(t)
	for _, name := range []string{"../x", "devstack/../../x", "/x", "C:/x", `devstack\shop\x`, "config.json", "devstack/shop", "proxy-ca/a/b", "devstack/shop//x", "mailbox/inbox/x/data", "mailbox/other/0123456789abcdef/data", "mailbox/inbox/0123456789abcdef/x"} {
		if p, err := movedPath(m.lay, places{}, name); err == nil {
			t.Errorf("%q was accepted: %s", name, p)
		}
	}
	for _, args := range []installArgs{{Projects: map[string]string{"../x": "a"}}, {Hosts: []string{"not a host"}}, {Item: "0123456789abcdef"}} {
		if err := m.hub.call(context.Background(), m.env, moveInstallOp, args, nil); err == nil {
			t.Errorf("%+v was accepted", args)
		}
	}
}

func TestMoveRefusesBeforeConnecting(t *testing.T) {
	env, _, home := edgeEnv(t)
	for _, args := range [][]string{{}, {"-host", "192.0.2.2"}, {"-host", "127.0.0.1", "-user", "ana"}, {"-host", "192.0.2.2", "-user", "ana", "-port", "70000"}} {
		if err := setupMoveCmd(context.Background(), env, args); err == nil {
			t.Errorf("%v was accepted", args)
		}
	}
	if exists(filepath.Join(home, ".ssh")) {
		t.Error("a key was created")
	}
}

// A reserve serves only the hub's copy: 'setup move' would replace the files of that copy with nothing set aside.
func TestSetupMoveRefusesAReserve(t *testing.T) {
	edgeEnv(t)
	info := layout.Layout{Home: "C:/g", Binary: "C:/g/gitsi.exe", Mailbox: "C:/g/mailbox", Jobs: "C:/g/jobs", Repos: "C:/g/repos"}.Info()
	info["version"], info["os"], info["hub-ops"], info["id"] = "5.0.0", "windows", "1", idPC
	reserve := servedHub{cfg: hub.Config{Agent: "t", Info: info, Reserve: true, Moved: &proto.ErrorPayload{Message: "this machine is not a hub"}}}
	if _, _, err := announceNewHub(t.Context(), reserve, config.Hub{Host: "192.0.2.1", User: "ana"}, false); err == nil || !strings.Contains(err.Error(), "not a hub") {
		t.Errorf("setup move takes a reserve for a hub: %v", err)
	}
	if lay, _, err := announceNewHub(t.Context(), reserve, config.Hub{Host: "192.0.2.1", User: "ana"}, true); err != nil || lay.Repos != "C:/g/repos" {
		t.Errorf("the hub cannot copy to its reserve: %+v %v", lay, err)
	}
}
