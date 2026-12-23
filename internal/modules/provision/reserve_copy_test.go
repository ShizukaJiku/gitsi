package provision

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/devstack"
	"github.com/ShizukaJiku/gitsi/internal/hubop"
	"github.com/ShizukaJiku/gitsi/internal/layout"
	"github.com/ShizukaJiku/gitsi/internal/machines"
)

// copies runs what the session of an edge starts on the hub, as if the last time was long ago.
func (h *hereTest) copies(m *herePC) (err error) {
	m.as(func() {
		if err := machines.Of(m.env.Config).KeepCopy(h.peer(m).id(), func(c *machines.Copy) { c.Tried = time.Time{} }); err != nil {
			h.Fatal(err)
		}
		err = copyToReserves(h.Context(), m.env, nil)
	})
	h.pc.reload()
	h.laptop.reload()
	return err
}

func (h *hereTest) status(m *herePC) (text string) {
	m.as(func() {
		var err error
		if text, _, err = Copied(h.Context(), m.env); err != nil {
			h.Fatal(err)
		}
	})
	return text
}

func TestTheCopyOfAReserveFollowsTheHub(t *testing.T) {
	h := newHereTest(t)
	hubRepos, repos := h.laptop.lay().Repos, h.pc.lay().Repos+reserveSuffix
	project := filepath.Join(h.pc.lay().Home, "devstack") + reserveSuffix
	refs := func(bare string) string {
		return h.git("--git-dir", bare, "for-each-ref", "--format=%(objectname) %(refname)")
	}
	same := func(name string) {
		t.Helper()
		if want, got := refs(filepath.Join(hubRepos, name+".git")), refs(filepath.Join(repos, name+".git")); got != want {
			t.Fatalf("%s holds\n%s\nand the hub\n%s", name, got, want)
		}
	}
	if s := h.status(h.pc); !strings.Contains(s, "never copied") {
		t.Errorf("status of the reserve: %s", s)
	}
	h.laptop.as(func() { h.commit(hubRepos, "gone", "refs/heads/main", "x") })
	if err := h.copies(h.laptop); err != nil {
		t.Fatal(err)
	}
	same("api")
	same("gone")
	if s := h.status(h.pc); !strings.Contains(s, "copied 0 s ago") {
		t.Errorf("status of the reserve: %s", s)
	}
	if s := h.status(h.laptop); !strings.HasPrefix(s, "pc copied 0 s ago") {
		t.Errorf("status of the hub: %s", s)
	}

	// everything that can change: a branch that moves, one rewritten, one deleted, one in the way of another, a mirror, a repo,
	// a private value, a host and the project itself
	api := filepath.Join(hubRepos, "api.git")
	h.laptop.as(func() {
		h.commit(hubRepos, "api", "refs/heads/old", "old")
		h.commit(hubRepos, "api", "refs/gitsi/mirror/main", "mirror")
	})
	if err := h.copies(h.laptop); err != nil {
		t.Fatal(err)
	}
	same("api")
	h.laptop.as(func() {
		for _, ref := range []string{"refs/heads/develop", "refs/heads/old", "refs/gitsi/mirror/main"} {
			h.git("--git-dir", api, "update-ref", "-d", ref)
		}
		h.commit(hubRepos, "api", "refs/heads/develop", "rewritten")
		h.commit(hubRepos, "api", "refs/heads/old/new", "in the way")
		h.commit(hubRepos, "api", "refs/gitsi/mirror/main", "rewritten mirror")
		if err := os.RemoveAll(filepath.Join(hubRepos, "gone.git")); err != nil {
			t.Fatal(err)
		}
		var values map[string]string
		b, err := os.ReadFile(filepath.Join(h.laptop.lay().Home, "devstack", "shop", "private", "shop.json"))
		if err = errors.Join(err, json.Unmarshal(b, &values)); err != nil {
			t.Fatal(err)
		}
		h.write(filepath.Join(values["CERTS"], "sub", "ca.crt"), "ca2")
		_ = h.laptop.env.Config.Update(func(c *config.Config) error { c.Agent.Hosts = []string{"other.example.com"}; return nil })
	})
	if err := h.copies(h.laptop); err != nil {
		t.Fatal(err)
	}
	same("api")
	if exists(filepath.Join(repos, "gone.git")) {
		t.Error("a repo the hub deleted is still there")
	}
	if b, _ := os.ReadFile(filepath.Join(project, "shop", "folders", "CERTS", "sub", "ca.crt")); string(b) != "ca2" {
		t.Errorf("private file: %q", b)
	}
	if exists(filepath.Join(h.pc.lay().Home, "before-move")) {
		t.Error("each copy leaves the private values of the one before")
	}
	if got := h.pc.env.Config.Agent.Hosts; !slices.Equal(got, []string{"other.example.com"}) {
		t.Errorf("hosts: %v", got)
	}

	h.laptop.as(func() {
		if err := os.RemoveAll(filepath.Join(h.laptop.lay().Home, "devstack", "shop")); err != nil {
			t.Fatal(err)
		}
	})
	for range 2 {
		if err := h.copies(h.laptop); err != nil {
			t.Fatal(err)
		}
	}
	if left, err := devstack.Registered(project); err != nil || len(left) != 0 {
		t.Errorf("a project the hub deleted would come back: %v %v", left, err)
	}
	if aside, _ := filepath.Glob(project + ".before-*"); len(aside) != 1 {
		t.Errorf("set aside: %v", aside)
	}
	if h.pc.env.Config.Role != config.RoleEdge || h.twoHubs {
		t.Error("a copy changed who is the hub")
	}
}

// The hub's disk of repos is not there: the copy, which would be the only one, stays.
func TestTheCopyOfAReserveOutlivesTheHubsFolder(t *testing.T) {
	h := newHereTest(t)
	if err := h.copies(h.laptop); err != nil {
		t.Fatal(err)
	}
	want, repos := h.develop(h.laptop), filepath.FromSlash(h.laptop.lay().Repos)
	if err := os.Rename(repos, repos+"-unplugged"); err != nil {
		t.Fatal(err)
	}
	if err := h.copies(h.laptop); err == nil || !strings.Contains(err.Error(), "is missing") {
		t.Errorf("%v", err)
	}
	if got := h.git("--git-dir", filepath.Join(h.pc.lay().Repos+reserveSuffix, "api.git"), "for-each-ref", "--format=%(objectname)", "refs/heads/develop"); got != want {
		t.Errorf("the copy holds %q, want %s", got, want)
	}
	if s := h.status(h.laptop); !strings.Contains(s, "the last attempt failed") {
		t.Errorf("status: %s", s)
	}
}

// A branch the hub rewrote is on the reserve at any moment: as it was, or as it is.
func TestARewrittenBranchIsNeverMissingOnTheReserve(t *testing.T) {
	h := newHereTest(t)
	if err := h.copies(h.laptop); err != nil {
		t.Fatal(err)
	}
	before, bare := h.develop(h.laptop), filepath.Join(h.pc.lay().Repos+reserveSuffix, "api.git")
	h.laptop.as(func() {
		h.git("--git-dir", filepath.Join(h.laptop.lay().Repos, "api.git"), "update-ref", "-d", "refs/heads/develop")
		h.commit(h.laptop.lay().Repos, "api", "refs/heads/develop", "rewritten")
	})
	after := h.develop(h.laptop)
	h.fail = func(int, string) (bool, bool) {
		if got := h.git("--git-dir", bare, "for-each-ref", "--format=%(objectname)", "refs/heads/develop"); got != before && got != after {
			t.Errorf("the reserve holds %q", got)
		}
		return false, false
	}
	if err := h.copies(h.laptop); err != nil {
		t.Fatal(err)
	}
	h.fail = nil
	if got := h.git("--git-dir", bare, "for-each-ref", "--format=%(objectname)", "refs/heads/develop"); got != after {
		t.Errorf("the reserve holds %s, want %s", got, after)
	}
	if b, _ := os.ReadFile(filepath.Join(h.pc.home, ".gitsi", "audit.log")); !strings.Contains(string(b), "api refs/heads/develop "+before) {
		t.Errorf("the audit does not name the commit it replaced: %s", b)
	}
}

// What only this machine has is named in status also when it is no reserve any more.
func TestStatusNamesWhatWasSetAsideWithoutAReserve(t *testing.T) {
	h := newHereTest(t)
	dir := t.TempDir()
	h.pc.as(func() {
		if err := errors.Join(machines.Of(h.pc.env.Config).KeepCopy(h.pc.id(), func(c *machines.Copy) { c.Kept = []string{dir} }),
			h.pc.env.Config.Update(func(c *config.Config) error { c.Reserve = config.Reserve{}; return nil })); err != nil {
			t.Fatal(err)
		}
	})
	if s := h.status(h.pc); !strings.Contains(s, dir) || strings.Contains(s, "what the hub holds") {
		t.Errorf("status: %q", s)
	}
}

// Another machine has the address of the reserve now.
func TestNothingIsCopiedToAnotherHostKey(t *testing.T) {
	h := newHereTest(t)
	withScanner(t, func(_ context.Context, host string, _ int) (string, error) { return host + " " + keyHub, nil })
	if err := h.copies(h.laptop); err == nil || !strings.Contains(err.Error(), "ssh-keygen -R 192.0.2.1. Then there, as Administrator: gitsi setup hub -reserve") {
		t.Errorf("%v", err)
	}
	if len(h.calls) != 0 {
		t.Errorf("it was asked: %v", h.calls)
	}
}

func TestTheCopyOfAReserveWaitsItsTurn(t *testing.T) {
	h := newHereTest(t)
	h.pc.sys.running = false
	if err := h.copies(h.laptop); err == nil {
		t.Fatal("the reserve is off")
	}
	if s := h.status(h.laptop); !strings.Contains(s, "pc never copied") || !strings.Contains(s, "the last attempt failed: ") {
		t.Errorf("status: %s", s)
	}
	h.pc.sys.running = true
	run := func() int {
		before := len(h.calls)
		h.laptop.as(func() {
			if err := copyToReserves(t.Context(), h.laptop.env, nil); err != nil {
				t.Fatal(err)
			}
		})
		return len(h.calls) - before
	}
	if n := run(); n != 0 {
		t.Errorf("it was tried a moment ago: %d operations", n)
	}
	if err := h.copies(h.laptop); err != nil {
		t.Fatal(err)
	}
	if s := h.status(h.laptop); strings.Contains(s, "failed") {
		t.Errorf("status after a good copy: %s", s)
	}
	calls := len(h.calls)
	if err := h.copies(h.laptop); err != nil {
		t.Fatal(err)
	}
	if again := h.calls[calls:]; slices.ContainsFunc(again, func(c string) bool { return strings.HasSuffix(c, moveInstallOp) }) {
		t.Errorf("nothing changed, and it sent files: %v", again)
	}

	// a move waits for the copy in progress, and says so
	old := copyWait
	copyWait = 0
	t.Cleanup(func() { copyWait = old })
	var release func()
	h.laptop.as(func() {
		var err error
		if release, err = machines.LockCopies(0); err != nil {
			t.Fatal(err)
		}
	})
	if err := h.pc.moveHere(); err == nil || !strings.Contains(err.Error(), "periodic copy") {
		t.Errorf("%v", err)
	}
	h.laptop.as(func() {
		if err := copyToReserves(t.Context(), h.laptop.env, nil); err != nil {
			t.Errorf("a second one at once: %v", err)
		}
	})
	release()
	want := h.develop(h.laptop)
	if err := h.pc.moveHere(); err != nil {
		t.Fatal(err)
	}
	h.isHub(h.pc, 1, want)
	if s := h.status(h.laptop); !strings.Contains(s, "what the hub holds: copied") {
		t.Errorf("the machine that was the hub: %s", s)
	}
	// it is not the hub: what an old session starts does nothing
	calls = len(h.calls)
	h.laptop.as(func() {
		if err := copyToReserves(t.Context(), h.laptop.env, nil); err != nil || len(h.calls) != calls {
			t.Errorf("%v, %v", err, h.calls[calls:])
		}
	})
}

func TestReadyRefusesWhatIsNotARef(t *testing.T) {
	h := newHereTest(t)
	h.pc.as(func() {
		for ref, commit := range map[string]string{"HEAD": strings.Repeat("a", 40), "--stdin": strings.Repeat("a", 40), "refs/heads/x": "main"} {
			raw := []byte(`{"unref":{"api":{"` + ref + `":"` + commit + `"}}}`)
			if _, err := hubMoveReady(t.Context(), h.pc.env, raw, nil); err == nil || errors.Is(err, os.ErrNotExist) {
				t.Errorf("%s %s: %v", ref, commit, err)
			}
		}
	})
}

// A certificate or a private file the hub no longer has does not come back when the reserve becomes the hub.
func TestAFileTheHubRemovedIsNotOnTheReserve(t *testing.T) {
	h := newHereTest(t)
	var there, here places
	h.laptop.as(func() { _, there, _ = ownPlaces(h.laptop.env.Config) })
	h.pc.as(func() { _, here, _ = ownPlaces(h.pc.env.Config) })
	ca := func(gateway, name string) string { return filepath.Join(gateway, "proxy-ca", name) }
	h.write(ca(there.gateway, "old.cer"), "old")
	h.write(ca(there.gateway, "company.cer"), "company")
	if err := h.copies(h.laptop); err != nil {
		t.Fatal(err)
	}
	private := filepath.Join(here.devstack+reserveSuffix, "shop", "folders", "CERTS", "sub", "ca.crt")
	for _, p := range []string{ca(here.gateway+reserveSuffix, "old.cer"), ca(here.gateway+reserveSuffix, "company.cer"), private} {
		if !exists(p) {
			t.Fatalf("not copied: %s", p)
		}
	}
	var values map[string]string
	b, err := os.ReadFile(filepath.Join(there.devstack, "shop", "private", "shop.json"))
	if err = errors.Join(err, json.Unmarshal(b, &values), os.Remove(ca(there.gateway, "old.cer")), os.Remove(filepath.Join(values["CERTS"], "sub", "ca.crt"))); err != nil {
		t.Fatal(err)
	}
	if err := h.copies(h.laptop); err != nil {
		t.Fatal(err)
	}
	if exists(ca(here.gateway+reserveSuffix, "old.cer")) || exists(private) {
		t.Error("what the hub removed is still in the copy")
	}
	if !exists(ca(here.gateway+reserveSuffix, "company.cer")) || !exists(filepath.Join(here.devstack+reserveSuffix, "shop", "private", "shop.json")) {
		t.Error("it lost what the hub still has")
	}
	for _, pattern := range []string{ca(here.gateway+reserveSuffix+".before-*", "old.cer"), filepath.Join(here.devstack+reserveSuffix+".before-*", "shop", "folders", "CERTS", "sub", "ca.crt")} {
		if aside, _ := filepath.Glob(pattern); len(aside) != 1 {
			t.Errorf("set aside in %s: %v", pattern, aside)
		}
	}
}

// A hub that was replaced while it copied changes nothing more on a reserve the later one has copied to.
func TestAReserveRefusesAHubThatWasReplaced(t *testing.T) {
	h := newHereTest(t)
	if err := h.copies(h.laptop); err != nil {
		t.Fatal(err)
	}
	repo := filepath.Join(h.pc.lay().Repos+reserveSuffix, "api.git")
	h.pc.as(func() {
		if err := machines.Of(h.pc.env.Config).KeepCopy(h.pc.id(), func(c *machines.Copy) { c.Term = 3 }); err != nil {
			t.Fatal(err)
		}
		own := *h.pc.env
		own.LayoutFn = func(context.Context) (layout.Layout, error) { return h.pc.lay(), nil }
		for op, args := range map[string]string{moveReadyOp: `{"term":2,"drop":["api"]}`, moveInstallOp: `{"term":2,"hosts":["old.example.com"],"mailbox":{}}`} {
			run := hubMoveReady
			if op == moveInstallOp {
				run = hubMoveInstall
			}
			var oe *hubop.Error
			if _, err := run(t.Context(), &own, []byte(args), nil); !errors.As(err, &oe) || oe.Code != hubop.CodeForbidden {
				t.Errorf("%s: %v", op, err)
			}
		}
	})
	h.pc.reload()
	if !exists(repo) || slices.Contains(h.pc.env.Config.Agent.Hosts, "old.example.com") {
		t.Error("the hub of before changed the copy")
	}
}
