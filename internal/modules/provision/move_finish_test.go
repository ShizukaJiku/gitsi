package provision

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/devstack"
	"github.com/ShizukaJiku/gitsi/internal/fsx"
	"github.com/ShizukaJiku/gitsi/internal/mailbox"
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
		s.running, s.admitted = false, nil
	}
	if strings.Contains(script, "Start-Service sshd") {
		s.running = true
		err = errors.Join(err, s.startErr)
	}
	return out, err
}

type finishTest struct {
	*moveTest
	sys *sshSystem
	h   *handover
}

// newFinishTest is a hub with a repo, a project and one item in each box, already copied to the new hub.
func newFinishTest(t *testing.T) *finishTest {
	m := newMoveTest(t)
	m.commit(m.lay.Repos, "api", "refs/heads/develop", "one")
	m.project()
	store := &mailbox.Store{Root: filepath.FromSlash(m.lay.Mailbox)}
	for box, name := range map[mailbox.Box]string{mailbox.Inbox: "for-the-hub", mailbox.Outbox: "for-an-edge"} {
		if _, err := store.Add(box, mailbox.Text, name, strings.NewReader(name)); err != nil {
			t.Fatal(err)
		}
	}
	if err := m.env.Config.Update(func(c *config.Config) error {
		c.Role = config.RoleHub
		c.Move.Hub = config.Hub{Host: "192.0.2.11", User: "ana", KeyFile: "/keys/gitsi", Alias: "gitsi-hub", OS: "windows"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := m.move(false, true); err != nil {
		t.Fatalf("%v\n%s", err, m.out)
	}
	f := &finishTest{moveTest: m, sys: &sshSystem{running: true, firewallSystem: firewallSystem{admitted: []string{"192.0.2.7", "192.0.2.8"}}}}
	f.reload()
	return f
}

func (f *finishTest) reload() {
	f.Helper()
	h, err := newHandover(f.env, f.hub, f.sys)
	if err != nil {
		f.Fatal(err)
	}
	h.docker = func(context.Context) (string, error) { return "", errors.New("no Docker") }
	f.h = h
}

func (f *finishTest) waiting(root string, box mailbox.Box) (names []string) {
	items, err := (&mailbox.Store{Root: filepath.FromSlash(root)}).List(box)
	if err != nil {
		f.Fatal(err)
	}
	for _, it := range items {
		names = append(names, it.Name)
	}
	return names
}

func (f *finishTest) isHub() {
	f.Helper()
	saved, err := config.Load()
	if err != nil || saved.Role != config.RoleHub || saved.Hub.Host != "" || saved.Move.Aside != "" || saved.Move.Hub.Host == "" {
		f.Errorf("configuration: %+v, %v", saved, err)
	}
	if !f.sys.running || !slices.Equal(f.sys.admitted, []string{"192.0.2.7", "192.0.2.8"}) {
		f.Errorf("SSH: running %v, admits %v", f.sys.running, f.sys.admitted)
	}
	projects, err := devstack.Registered(filepath.Join(f.lay.Home, "devstack"))
	if err != nil || len(projects) != 1 || !exists(filepath.Join(f.lay.Home, "devstack", "shop", "private", "shop.json")) {
		f.Errorf("projects: %v, %v", projects, err)
	}
	if got := f.waiting(f.lay.Mailbox, mailbox.Outbox); len(got) != 1 {
		f.Errorf("outbox: %v", got)
	}
	if left, _ := filepath.Glob(filepath.Join(f.lay.Home, "hub-*")); len(left) != 0 {
		f.Errorf("left behind: %v", left)
	}
	if b, _ := os.ReadFile(filepath.Join(filepath.Dir(f.lay.Home), ".ssh", "config")); strings.Contains(string(b), blockStart) {
		f.Error("the SSH alias of the other hub stayed")
	}
}

func TestFinishHandsOverAndUndoBringsTheHubBack(t *testing.T) {
	f := newFinishTest(t)
	ctx := context.Background()
	if got := f.waiting(f.dest.lay.Mailbox, mailbox.Outbox); len(got) != 0 {
		t.Fatalf("the plain copy took the mailbox: %v", got)
	}
	if err := f.h.finish(ctx, true, false); err != nil {
		t.Fatal(err)
	}
	f.isHub()
	if err := f.h.finish(ctx, false, false); err == nil || !strings.Contains(err.Error(), "still the hub") {
		t.Fatalf("without a yes: %v", err)
	}
	f.isHub()

	late := f.commit(f.lay.Repos, "api", "refs/heads/develop", "pushed after the first copy")
	if err := f.h.finish(ctx, false, true); err != nil {
		t.Fatalf("%v\n%s", err, f.out)
	}
	saved, err := config.Load()
	if err != nil || saved.Role != config.RoleEdge || !reflect.DeepEqual(saved.Hub, f.env.Config.Move.Hub) || saved.RemoteName == "" {
		t.Fatalf("configuration: %+v, %v", saved, err)
	}
	if f.sys.running || f.sys.admitted != nil {
		t.Error("SSH is still open")
	}
	if f.theirRef("api", "refs/heads/develop") != late {
		t.Error("the last push did not reach the new hub")
	}
	if !slices.Equal(f.waiting(f.dest.lay.Mailbox, mailbox.Inbox), []string{"for-the-hub"}) || !slices.Equal(f.waiting(f.dest.lay.Mailbox, mailbox.Outbox), []string{"for-an-edge"}) {
		t.Error("the waiting items are not in the same boxes there")
	}
	if exists(filepath.Join(f.lay.Home, "devstack")) || !exists(filepath.Join(f.lay.Repos, "api.git")) {
		t.Error("the state must be set aside and the repos must stay")
	}
	if b, _ := os.ReadFile(filepath.Join(filepath.Dir(f.lay.Home), ".ssh", "config")); !strings.Contains(string(b), "192.0.2.11") {
		t.Errorf("the SSH alias is missing: %s", b)
	}
	f.h.nextSteps()
	if strings.Contains(f.out.String(), "policy set clip on") {
		t.Errorf("the clipboard was not shared here:\n%s", f.out)
	}
	f.env.Config.Policy.AllowClip = true
	f.h.nextSteps()
	for _, want := range []string{"There: gitsi policy set clip on", "setup edge -host 192.0.2.11 -user ana", "gitsi policy set exec on", "git remote set-url"} {
		if !strings.Contains(f.out.String(), want) {
			t.Errorf("missing %q:\n%s", want, f.out)
		}
	}

	// what the edge makes under the same names, and what is done on the new hub
	f.write(filepath.Join(f.lay.Home, "devstack", "shop", "edge-dev.json"), "edge values")
	f.commit(f.dest.lay.Repos, "api", "refs/heads/feature", "done there")
	f.commit(f.dest.lay.Repos, "new", "refs/heads/main", "done there")
	f.reload()
	f.out.Reset()
	if err := f.h.undo(ctx, nil, false, true); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"repo api: feature", "repo new: only there", "mailbox: 2 waiting items"} {
		if !strings.Contains(f.out.String(), want) {
			t.Errorf("missing %q:\n%s", want, f.out)
		}
	}
	f.isHub()
	if kept, _ := filepath.Glob(filepath.Join(f.lay.Home, "edge-*", "devstack", "shop", "edge-dev.json")); len(kept) != 1 {
		t.Errorf("the edge's own files: %v", kept)
	}
}

// Nobody is left without a hub: whatever fails after SSH closed puts everything back.
func TestFinishThatFailsPutsTheHubBack(t *testing.T) {
	f := newFinishTest(t)
	f.commit(f.lay.Repos, "api", "refs/heads/develop", "two")
	if err := f.move(false, true); err != nil {
		t.Fatal(err)
	}
	f.dest.failOp = moveInstallOp // only the mailbox is left to copy: the last copy fails
	err := f.h.finish(context.Background(), false, true)
	if err == nil || !strings.Contains(err.Error(), "Everything is back as it was") {
		t.Fatalf("%v", err)
	}
	f.isHub()

	// and it can be tried again
	f.dest.failOp = ""
	if err := f.h.finish(context.Background(), false, true); err != nil {
		t.Fatal(err)
	}
}

// A -finish that was cut in the middle of setting the state aside can be undone.
func TestUndoAfterACutFinish(t *testing.T) {
	f := newFinishTest(t)
	if err := f.env.Config.Update(func(c *config.Config) error {
		c.Move.Aside, c.Move.Admitted, c.Move.SSHPort = "hub-cut", f.sys.admitted, 22
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	f.sys.running, f.sys.admitted = false, nil
	if err := moveIfThere(filepath.Join(f.lay.Home, "devstack"), filepath.Join(f.lay.Home, "hub-cut", "devstack")); err != nil {
		t.Fatal(err)
	}
	if err := handoverCmd(context.Background(), f.env, "windows", func() bool { return true }, false, false, true); err == nil || !strings.Contains(err.Error(), "-undo") {
		t.Fatalf("a second -finish: %v", err)
	}
	if err := f.h.undo(context.Background(), errors.New("it is off"), false, true); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(f.out.String(), "could not be asked") {
		t.Errorf("%s", f.out)
	}
	f.isHub()
}

func TestFinishRefusesWhileTheHubIsInUse(t *testing.T) {
	f := newFinishTest(t)
	work := filepath.Join(f.lay.Home, "devstack", "shop")
	job := filepath.Join(filepath.FromSlash(f.lay.Jobs), "0a0b0c0d", "running")
	f.write(job, "")
	for want, hold := range map[string]func() func(){
		"job 0a0b0c0d is still running": func() func() {
			release, err := fsx.Lock(job, 0)
			if err != nil {
				t.Fatal(err)
			}
			return release
		},
		"another operation is deploying shop": func() func() {
			release, err := devstack.LockProject(work)
			if err != nil {
				t.Fatal(err)
			}
			return release
		},
		"docker stop shop-app-1": func() func() {
			old := f.h.docker
			f.h.docker = func(context.Context) (string, error) {
				return "shop-app-1\t" + filepath.Join(work, "registry", "x") + "\nunrelated\t" + t.TempDir() + "\nplain\t\n", nil
			}
			return func() { f.h.docker = old }
		},
	} {
		release := hold()
		err := f.h.finish(context.Background(), false, true)
		release()
		if err == nil || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "unrelated") {
			t.Errorf("%s: %v", want, err)
		}
		f.isHub()
	}
}

func TestHandoverRefusesBeforeConnecting(t *testing.T) {
	env, _, _ := edgeEnv(t)
	admin := func() bool { return true }
	run := func(undo bool) error {
		return handoverCmd(context.Background(), env, "windows", admin, undo, false, true)
	}
	if err := run(true); err == nil || !strings.Contains(err.Error(), "nothing to undo") {
		t.Error(err)
	}
	if err := run(false); err == nil || !strings.Contains(err.Error(), "not a hub") {
		t.Error(err)
	}
	env.Config.Role = config.RoleHub
	if err := run(false); err == nil || !strings.Contains(err.Error(), "copy this hub first") {
		t.Error(err)
	}
	env.Config.Move.Hub = config.Hub{Host: "192.0.2.2", User: "ana"}
	admin = func() bool { return false }
	if err := run(false); err == nil || !strings.Contains(err.Error(), "administrator") {
		t.Error(err)
	}
	for _, args := range [][]string{{"-finish", "-undo"}, {"-finish", "-host", "192.0.2.2"}, {"-undo", "extra"}} {
		if err := setupMoveCmd(context.Background(), env, args); err == nil || !strings.Contains(err.Error(), "usage") {
			t.Errorf("%v: %v", args, err)
		}
	}
}

// The items that come keep their numbers, so the new hub must not give those numbers again.
func TestFinishKeepsMailboxNumbersUnique(t *testing.T) {
	f := newFinishTest(t)
	f.write(filepath.Join(filepath.FromSlash(f.lay.Mailbox), ".seq"), "40\n")
	old := &mailbox.Store{Root: filepath.FromSlash(f.lay.Mailbox)}
	if _, err := old.Add(mailbox.Inbox, mailbox.Text, "numbered", strings.NewReader("x")); err != nil {
		t.Fatal(err)
	}
	if err := f.h.finish(context.Background(), false, true); err != nil {
		t.Fatalf("%v\n%s", err, f.out)
	}
	there := &mailbox.Store{Root: filepath.FromSlash(f.dest.lay.Mailbox)}
	it, err := there.Add(mailbox.Inbox, mailbox.Text, "new", strings.NewReader("y"))
	if err != nil || it.N <= 41 {
		t.Fatalf("the new item has number %d (%v), and the moved one 41", it.N, err)
	}
}

// A machine that was a hub before has items of its own: they give way to the ones that come, which keep their numbers.
func TestFinishRenumbersTheNewHubsOwnItems(t *testing.T) {
	f := newFinishTest(t)
	old := &mailbox.Store{Root: filepath.FromSlash(f.lay.Mailbox)}
	there := &mailbox.Store{Root: filepath.FromSlash(f.dest.lay.Mailbox)}
	for _, name := range []string{"a", "b"} {
		if _, err := old.Add(mailbox.Inbox, mailbox.Text, "moved-"+name, strings.NewReader(name)); err != nil {
			t.Fatal(err)
		}
		if _, err := there.Add(mailbox.Outbox, mailbox.Text, "own-"+name, strings.NewReader(name)); err != nil {
			t.Fatal(err)
		}
	}
	before, err := old.List(mailbox.Inbox)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.h.finish(context.Background(), false, true); err != nil {
		t.Fatalf("%v\n%s", err, f.out)
	}
	names := map[int]string{}
	for _, box := range []mailbox.Box{mailbox.Inbox, mailbox.Outbox} {
		items, err := there.List(box)
		if err != nil {
			t.Fatal(err)
		}
		for _, it := range items {
			if names[it.N] != "" {
				t.Errorf("%s and %s are both number %d", names[it.N], it.Name, it.N)
			}
			names[it.N] = it.Name
		}
	}
	for _, it := range before {
		if names[it.N] != it.Name {
			t.Errorf("number %d was %s and is now %s", it.N, it.Name, names[it.N])
		}
	}
	if len(names) < 4 {
		t.Errorf("items missing: %v", names)
	}
}
