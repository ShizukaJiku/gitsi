package provision

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/cleanup"
	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/fault"
	"github.com/ShizukaJiku/gitsi/internal/hubview"
	"github.com/ShizukaJiku/gitsi/internal/layout"
	"github.com/ShizukaJiku/gitsi/internal/machines"
	"github.com/ShizukaJiku/gitsi/internal/mailbox"
)

// lost is a hub that copied to its reserve, worked on alone and went off; and the reserve took its place and worked too.
type lost struct {
	*hereTest
	own, theirs, alone string // commits: only the old hub's develop, the new hub's, and a repo only the old hub has
}

func newLost(t *testing.T) lost {
	t.Helper()
	h := lost{hereTest: newHereTest(t)}
	h.laptop.as(func() { h.commit(h.laptop.lay().Repos, "same", "refs/heads/main", "same") })
	if err := h.copies(h.laptop); err != nil {
		t.Fatal(err)
	}
	h.laptop.as(func() {
		h.own = h.commit(h.laptop.lay().Repos, "api", "refs/heads/develop", "only on the laptop")
		h.alone = h.commit(h.laptop.lay().Repos, "alone", "refs/heads/main", "only on the laptop")
		private := filepath.Join(h.laptop.lay().Home, "devstack", "shop", "private", "shop.json")
		var values map[string]string
		b, err := os.ReadFile(private)
		if err = errors.Join(err, json.Unmarshal(b, &values)); err != nil {
			t.Fatal(err)
		}
		values["TOKEN"] = "only on the laptop"
		b, _ = json.Marshal(values)
		h.write(private, string(b))
	})
	h.laptop.sys.running = false
	// what a move that was cut had already brought
	if _, err := (&mailbox.Store{Root: filepath.FromSlash(h.pc.lay().Mailbox)}).Add(mailbox.Inbox, mailbox.Text, "arrived", strings.NewReader("x")); err != nil {
		t.Fatal(err)
	}
	if err := h.pc.moveHere("-force"); err != nil {
		t.Fatalf("%v\n%s", err, h.pc.out)
	}
	if s := h.status(h.pc); !strings.Contains(s, "mailbox.before-") || !strings.Contains(h.pc.out.String(), "1 mailbox items") {
		t.Errorf("what had arrived was set aside in silence: %s\n%s", s, h.pc.out)
	}
	if h.pc.env.Config.Role != config.RoleHub || !strings.Contains(h.pc.out.String(), "copy, of ") {
		t.Fatalf("%+v\n%s", h.pc.env.Config, h.pc.out)
	}
	h.pc.as(func() { h.theirs = h.commit(h.pc.lay().Repos, "api", "refs/heads/develop", "on the pc") })
	h.laptop.sys.running = true
	return h
}

// stoodDown checks that the machine that was the hub is an edge, and that nothing of its own was lost.
func (h lost) stoodDown() {
	h.Helper()
	if c := h.laptop.env.Config; c.Role != config.RoleEdge || c.Hub.Host != h.pc.addr || c.Reserve.Host != h.laptop.addr {
		h.Fatalf("the laptop: %+v", c)
	}
	home := h.laptop.lay().Home
	only := func(pattern string) string {
		h.Helper()
		found, _ := filepath.Glob(filepath.Join(filepath.FromSlash(home), pattern))
		if len(found) != 1 {
			h.Fatalf("%s: %v", pattern, found)
		}
		return found[0]
	}
	for name, commit := range map[string]string{"api": h.own, "alone": h.alone} {
		if got := h.git("--git-dir", only("repos.before-*/"+name+".git"), "for-each-ref", "--format=%(objectname)"); !strings.Contains(got, commit) {
			h.Errorf("%s set aside holds %s, want %s", name, got, commit)
		}
	}
	if same, _ := filepath.Glob(filepath.Join(filepath.FromSlash(home), "repos.before-*", "same.git")); len(same) != 0 {
		h.Errorf("a repo that is the same on both was set aside: %v", same)
	}
	if b, _ := os.ReadFile(only("devstack.before-*/shop/private/shop.json")); !strings.Contains(string(b), "only on the laptop") {
		h.Errorf("private values: %s", b)
	}
	if items, err := (&mailbox.Store{Root: only("mailbox.before-*")}).List(mailbox.Inbox); err != nil || len(items) != 1 {
		h.Errorf("mailbox: %v %v", items, err)
	}
	for _, m := range []*herePC{h.laptop, h.pc} {
		if got := cleanup.Aside(m.lay(), time.Now().AddDate(1, 0, 0), false); len(got) != 0 {
			h.Errorf("what may be only on %s expired: %+v", m.name, got)
		}
	}
	if s := h.status(h.laptop); strings.Count(s, ".before-") != 3 {
		h.Errorf("status does not say where it is: %s", s)
	}
	if got := h.develop(h.pc); got != h.theirs {
		h.Errorf("develop on the hub is %s, want %s", got, h.theirs)
	}
	h.laptop.as(func() {
		if m, ok := machines.Elsewhere(h.laptop.env.Config); !ok || m.Hub.ID != h.pc.id() || m.Term != 1 {
			h.Errorf("the laptop does not say who is the hub: %+v", m)
		}
	})
}

func TestForceAndTheHubThatComesBack(t *testing.T) {
	for _, first := range []string{"laptop", "pc"} { // which of the two sees the other
		t.Run(first, func(t *testing.T) {
			h := newLost(t)
			sees := h.laptop
			if first == "pc" {
				sees = h.pc
			}
			if err := h.copies(sees); err != nil {
				t.Fatal(err)
			}
			h.stoodDown()

			// the new hub copies to it, and then it can be the hub again
			if err := h.copies(h.pc); err != nil {
				t.Fatal(err)
			}
			h.stoodDown()
			h.twoHubs = false
			h.greet(h.laptop)
			if err := h.laptop.moveHere(); err != nil {
				t.Fatalf("%v\n%s", err, h.pc.out)
			}
			if h.laptop.env.Config.Role != config.RoleHub || h.pc.env.Config.Role != config.RoleEdge || h.twoHubs || h.develop(h.laptop) != h.theirs {
				t.Errorf("going back: %+v, develop %s", h.laptop.env.Config, h.develop(h.laptop))
			}
		})
	}
}

func TestStandDownCutAtEveryStep(t *testing.T)   { cutStandDown(t, false) }
func TestStandDownLosesEveryAnswer(t *testing.T) { cutStandDown(t, true) }

// Whatever is cut while the old hub stands down (with after, only the answer), what only it has is still there, and the next try
// ends it.
func cutStandDown(t *testing.T, after bool) {
	h := newLost(t)
	before := len(h.calls)
	if err := h.copies(h.pc); err != nil {
		t.Fatal(err)
	}
	steps := h.calls[before:]
	for i, step := range steps { // from the first change on its copy, it is a copy like any other (TestMoveHereCutAtEveryStep)
		if strings.HasSuffix(step, moveReadyOp) {
			steps = steps[:i+1]
			break
		}
	}
	t.Logf("operations: %v", steps)
	for i, step := range steps {
		if after && strings.HasSuffix(step, moveStateOp) {
			continue
		}
		t.Run(strconv.Itoa(i+1), func(t *testing.T) {
			t.Log(step)
			h := newLost(t)
			n := len(h.calls) + i + 1
			h.fail = func(c int, _ string) (bool, bool) { return c == n && !after, c == n && after }
			_ = h.copies(h.pc)
			h.fail = nil
			if err := h.copies(h.pc); err != nil {
				t.Fatal(err)
			}
			h.stoodDown()
		})
	}
}

// The hub that was replaced comes back and sees a reserve before the machine that took its place.
func TestAReserveTakesNoCopyOfAnEarlierHub(t *testing.T) {
	for name, learn := range map[string]func(h *hereTest) error{
		"it follows the later hub": func(h *hereTest) error {
			_, err := machines.KeepMandate(machines.Mandate{Term: 1, Hub: machines.Machine{ID: strings.Repeat("a", 32)}})
			return err
		},
		"the later hub only copied to it": func(h *hereTest) error {
			_, err := hubMoveReady(t.Context(), h.pc.env, []byte(`{"term":1}`), nil)
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHereTest(t)
			if err := h.copies(h.laptop); err != nil {
				t.Fatal(err)
			}
			var later string
			h.pc.as(func() {
				if err := learn(h); err != nil {
					t.Fatal(err)
				}
				later = h.commit(h.pc.lay().Repos+reserveSuffix, "api", "refs/heads/develop", "of the later hub")
			})
			if err := h.copies(h.laptop); err == nil || !strings.Contains(err.Error(), "later change of hub") {
				t.Errorf("%v", err)
			}
			if got := h.git("--git-dir", filepath.Join(h.pc.lay().Repos+reserveSuffix, "api.git"), "for-each-ref", "--format=%(objectname)", "refs/heads/develop"); got != later {
				t.Errorf("develop went back to %s, want %s", got, later)
			}
		})
	}
}

func TestForceRefuses(t *testing.T) {
	h := newHereTest(t)
	refused := func(want string) {
		t.Helper()
		err := h.pc.moveHere("-force")
		refuses(t, want, err, want)
		if h.pc.env.Config.Role != config.RoleEdge {
			t.Fatal("it became the hub")
		}
	}
	refused("the hub answers")
	h.laptop.sys.running = false
	refused("no complete copy")
	h.laptop.sys.running = true
	if err := h.copies(h.laptop); err != nil {
		t.Fatal(err)
	}
	h.laptop.sys.running = false
	if err := h.pc.moveHere("-force", "-dry-run"); err != nil || h.pc.env.Config.Role != config.RoleEdge || !strings.Contains(h.pc.out.String(), "Nothing was changed") ||
		!strings.Contains(h.pc.out.String(), "left them: ana@ANA") {
		t.Errorf("%v\n%s", err, h.pc.out)
	}
	cut := errCut
	errCut = &fault.Error{Kind: fault.Auth, Msg: "permission denied"}
	t.Cleanup(func() { errCut = cut })
	refused("Turn it off first")
}

// A machine cannot make a hub stand down by asking: it must be the hub, with a later term.
func TestYieldChecksWhoAsks(t *testing.T) {
	h := newHereTest(t)
	h.laptop.as(func() {
		_, err := hubMoveYield(t.Context(), h.laptop.env, []byte(`{"id":"0123456789abcdef0123456789abcdef"}`), nil)
		refuses(t, "unknown machine", err, "does not know that machine")
		_, err = hubMoveYield(t.Context(), h.laptop.env, []byte(`{"id":"`+h.pc.id()+`"}`), nil)
		if err == nil {
			t.Error("an edge made the hub stand down")
		}
	})
	if h.laptop.reload(); h.laptop.env.Config.Role != config.RoleHub {
		t.Error("it is not the hub any more")
	}
}

// A copy that was under way when the reserve became the hub ends there.
func TestTheNewHubTakesNothingOfACopyUnderWay(t *testing.T) {
	h := newLost(t)
	h.pc.as(func() {
		_, err := hubMoveInstall(t.Context(), h.pc.env, []byte(`{"hosts":["old.example.com"],"mailbox":{}}`), nil)
		refuses(t, "a copy", err, "this machine is the hub")
	})
}

// The copy came from a hub that had replaced the one this machine still used: its term counts, and its address is not the old one's.
func TestForceFollowsTheTermOfItsCopy(t *testing.T) {
	h := newHereTest(t)
	if err := h.copies(h.laptop); err != nil {
		t.Fatal(err)
	}
	later := strings.Repeat("a", 32)
	h.pc.as(func() {
		for _, args := range []string{`{"term":4}`, `{"term":4,"done":{"id":"` + later + `","name":"carl@CARL"}}`} {
			if _, err := hubMoveReady(t.Context(), h.pc.env, []byte(args), nil); err != nil {
				t.Fatal(err)
			}
		}
	})
	h.laptop.sys.running = false
	if err := h.pc.moveHere("-force"); err != nil || !strings.Contains(h.pc.out.String(), "carl@CARL will not be told") {
		t.Fatalf("%v\n%s", err, h.pc.out)
	}
	h.pc.as(func() {
		if known, err := machines.KnownMandate(); err != nil || known.Term != 5 {
			t.Errorf("mandate: %+v %v", known, err)
		}
		if list, err := machines.Of(h.pc.env.Config).Reserves(""); err != nil || slices.ContainsFunc(list, func(m machines.Machine) bool { return m.ID == later }) {
			t.Errorf("reserves: %+v %v", list, err)
		}
	})
}

// The hub went to another machine while this one was off, and that one is lost: the machine that was the hub before only says where it
// went, and that is no reason to refuse.
func TestForceReplacesALostHubItNeverUsed(t *testing.T) { forceNeverUsed(t, false) }

// That hub had started its first copy here, and it was cut: the copy is still of the earlier one.
func TestForceReplacesALostHubThatWasCopying(t *testing.T) { forceNeverUsed(t, true) }

func forceNeverUsed(t *testing.T, copying bool) {
	h := newHereTest(t)
	if err := h.copies(h.laptop); err != nil {
		t.Fatal(err)
	}
	if copying {
		h.pc.as(func() {
			if _, err := hubMoveReady(t.Context(), h.pc.env, []byte(`{"term":3}`), nil); err != nil {
				t.Fatal(err)
			}
		})
	}
	b := machines.Machine{ID: strings.Repeat("a", 32), Name: "carl@CARL", Reserve: machines.Reserve{Reserve: config.Reserve{Host: "192.0.2.77", Port: 22, TunnelHost: "ssh.example.com"}, User: "carl", HostKey: edFP}}
	var asked []string
	withTunnelScanner(t, "", &asked)
	h.laptop.as(func() {
		_, err := machines.KeepMandate(machines.Mandate{Term: 3, Hub: b})
		err = errors.Join(err, h.laptop.env.Config.Update(func(c *config.Config) error {
			c.Role, c.Hub = config.RoleEdge, config.Hub{Host: "192.0.2.77", User: "carl"}
			return nil
		}))
		if err != nil {
			t.Fatal(err)
		}
	})
	answers := false
	oldGreet := greetHub
	t.Cleanup(func() { greetHub = oldGreet })
	greetHub = func(_ context.Context, hub config.Hub) (layout.Layout, hubview.Announced, error) {
		if answers && hub.Host == "192.0.2.77" {
			return layout.Layout{Repos: "C:/b/repos"}, hubview.Announced{ID: b.ID, Term: 3}, nil
		}
		return layout.Layout{}, hubview.Announced{}, errSilent
	}
	scan := hostScanner // what a machine that is off looks like first: it presents no key
	missing, login := false, false
	cancel := func() {}
	withScanner(t, func(ctx context.Context, host string, port int) (string, error) {
		switch {
		case missing:
			return "", fmt.Errorf("ssh-keyscan is required: %w", exec.ErrNotFound)
		case host == "192.0.2.77" && !answers && !login:
			cancel()
			return "", errors.New("the hub presented no ed25519 key")
		}
		return scan(ctx, host, port)
	})
	withTunnelScanner(t, keyA, &asked) // it is on, behind its tunnel, with another key than the one this machine was told
	if err := h.pc.moveHere("-force"); err == nil || h.pc.env.Config.Role != config.RoleEdge {
		t.Fatalf("it took the place of a hub that is on, with another key: %v", err)
	}
	withTunnelScanner(t, "", &asked)
	login = true // it presents its key, and then closes the connection
	if err := h.pc.moveHere("-force"); err == nil || h.pc.env.Config.Role != config.RoleEdge {
		t.Fatalf("it took the place of a hub that is on: %v", err)
	}
	login = false
	h.pc.as(func() { // Ctrl-C while it is asked
		ctx, stop := context.WithCancel(t.Context())
		cancel = stop
		if err := forceHere(ctx, h.pc.env, h.pc.home, false, true); !errors.Is(err, context.Canceled) || h.pc.env.Config.Role != config.RoleEdge {
			t.Fatalf("it went on after being cancelled: %v", err)
		}
		cancel = func() {}
	})
	missing = true
	if err := h.pc.moveHere("-force"); err == nil || h.pc.env.Config.Role != config.RoleEdge {
		t.Fatalf("nothing here can tell whether that hub answers, and it took its place: %v", err)
	}
	missing, answers = false, true
	if err := h.pc.moveHere("-force"); err == nil || h.pc.env.Config.Role != config.RoleEdge {
		t.Fatalf("it took the place of a hub that answers: %v", err)
	}
	answers = false
	if err := h.pc.moveHere("-force", "-dry-run"); err != nil || h.pc.env.Config.Role != config.RoleEdge || !strings.Contains(h.pc.out.String(), "The hub (carl@CARL) does not answer") ||
		!strings.Contains(h.pc.out.String(), "before the last change of hub") {
		t.Fatalf("%v\n%s", err, h.pc.out)
	}
	if err := h.pc.moveHere("-force"); err != nil || h.pc.env.Config.Role != config.RoleHub {
		t.Fatalf("%v\n%s", err, h.pc.out)
	}
	h.pc.as(func() {
		if known, err := machines.KnownMandate(); err != nil || known.Term != 4 {
			t.Errorf("mandate: %+v %v", known, err)
		}
		if list, err := machines.Of(h.pc.env.Config).Reserves(""); err != nil || !slices.ContainsFunc(list, func(m machines.Machine) bool { return m.ID == b.ID }) {
			t.Errorf("the hub it replaced would not be told: %+v %v", list, err)
		}
	})
}
