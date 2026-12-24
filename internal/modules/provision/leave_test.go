package provision

import (
	"errors"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/cleanup"
	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/gateway"
	"github.com/ShizukaJiku/gitsi/internal/machines"
	"github.com/ShizukaJiku/gitsi/internal/mailbox"
)

// A folder in use while the hub hands over: the machine that was the hub says so, and closes it as soon as it can.
func TestAFolderInUseIsPutAwayLater(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("elsewhere an open file does not stop a rename")
	}
	h := newHereTest(t)
	want, repos := h.develop(h.laptop), filepath.FromSlash(h.laptop.lay().Repos)
	inUse, err := os.Open(filepath.Join(repos, "api.git", "HEAD"))
	if err != nil {
		t.Fatal(err)
	}
	defer inUse.Close()
	if err := h.pc.moveHere(); err != nil {
		t.Fatalf("%v\n%s", err, h.laptop.out)
	}
	if s := h.status(h.laptop); !strings.Contains(s, "never copied") || !strings.Contains(s, "in use") || !strings.Contains(s, repos) {
		t.Errorf("status: %s", s)
	}
	if err := h.copies(h.pc); err == nil {
		t.Error("it took a copy with the folder of the hub still open")
	}
	var late string // pushed by an edge that still used it
	h.laptop.as(func() { late = h.commit(h.laptop.lay().Repos, "api", "refs/heads/late", "late") })
	inUse.Close()
	if err := h.copies(h.pc); err != nil {
		t.Fatal(err)
	}
	h.putAway(late)
	if got := h.git("--git-dir", filepath.Join(repos+reserveSuffix, "api.git"), "for-each-ref", "--format=%(objectname) %(refname)"); got != want+" refs/heads/develop" {
		t.Errorf("the copy holds %s, want %s", got, want)
	}
}

// putAway checks that nothing of the laptop is under the hub's names, and that the commit it alone has is where status says.
func (h *hereTest) putAway(commit string) {
	h.Helper()
	lay := h.laptop.lay()
	if n, err := waitingMail(filepath.FromSlash(lay.Mailbox)); n != 0 || err != nil || exists(filepath.FromSlash(lay.Repos)) {
		h.Errorf("a push or a delivery would still be taken: %d items, %v", n, err)
	}
	found, _ := filepath.Glob(filepath.FromSlash(lay.Repos) + ".before-*")
	for _, dir := range found {
		if strings.Contains(h.git("--git-dir", filepath.Join(dir, "api.git"), "for-each-ref", "--format=%(objectname)"), commit) {
			if s := h.status(h.laptop); !strings.Contains(s, dir) {
				h.Errorf("status does not name %s: %s", dir, s)
			}
			return
		}
	}
	h.Errorf("%s is in none of %v", commit, found)
}

// cede hands over from the laptop, in its place, without what follows.
func (h *hereTest) cede() {
	h.Helper()
	list, err := machines.Of(h.laptop.env.Config).Reserves("")
	if err != nil {
		h.Fatal(err)
	}
	w := &hubMove{env: h.laptop.env, sys: h.laptop, p: moveProgress{To: list[0], You: machines.Reserve{Reserve: config.Reserve{Host: h.laptop.addr, Port: 22}}}}
	me, merr := thisMachine()
	if err := errors.Join(merr, w.dial(h.Context())); err != nil {
		h.Fatal(err)
	}
	if _, err := w.cede(h.Context(), me); err != nil {
		h.Fatal(err)
	}
}

// It is paired with another hub before it ends that: what it knows of the earlier one does not come back.
func TestWhatFollowsCedingForgetsTheEarlierHub(t *testing.T) {
	h := newHereTest(t)
	h.laptop.as(func() {
		h.cede()
		err := errors.Join(h.laptop.env.Config.Update(func(c *config.Config) error { c.Hub.Host = "192.0.2.77"; return nil }), machines.ForgetHub(),
			finishLeaving(t.Context(), h.laptop.env))
		if known, kerr := machines.KnownMandate(); err != nil || kerr != nil || known.Term != 0 {
			t.Errorf("%+v %v %v", known, err, kerr)
		}
	})
}

// The process that hands over dies after ceding: the next command of that machine ends its work.
func TestWhatFollowsCedingIsEndedLater(t *testing.T) {
	move := func(from, to string) func(places) error {
		return func(at places) error { return os.Rename(at.devstack+from, at.devstack+to) }
	}
	for name, cut := range map[string]func(places) error{
		"nothing done":           func(places) error { return nil },
		"a folder put away":      move("", reserveSuffix),
		"the edge's not renamed": func(at places) error { return errors.Join(os.Mkdir(at.devstack+edgeSuffix, 0o700), move("", ".x")(at)) },
	} {
		t.Run(name, func(t *testing.T) {
			h := newHereTest(t)
			want := h.develop(h.laptop)
			var at places
			h.laptop.as(func() {
				h.cede()
				var err error
				if _, at, err = ownPlaces(h.laptop.env.Config); err != nil {
					t.Fatal(err)
				}
				if err := cut(at); err != nil {
					t.Fatal(err)
				}
				for range 2 { // and once more does nothing
					if err := finishLeaving(t.Context(), h.laptop.env); err != nil {
						t.Fatal(err)
					}
				}
			})
			h.putAway(want)
			if exists(at.devstack+edgeSuffix) || strings.HasPrefix(name, "the edge") != exists(at.devstack) {
				t.Error("devstack is not the edge's")
			}
			if b, err := os.ReadFile(filepath.Join(h.laptop.home, ".ssh", "config")); err != nil || !strings.Contains(string(b), "HostName "+h.pc.addr) {
				t.Errorf("ssh config: %s %v", b, err)
			}
		})
	}
}

// The hub's gateway outlives the session that started it: a machine that is not the hub any more stops it.
func TestCedingStopsTheHubsGateway(t *testing.T) {
	h := newHereTest(t)
	free, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	free.Close()
	t.Setenv("GITSI_GATEWAY_CONTROL", free.Addr().String())
	h.laptop.as(func() {
		opts, err := gateway.LocalOptions()
		if err != nil {
			t.Fatal(err)
		}
		ended := make(chan error, 1)
		go func() { ended <- gateway.Run(t.Context(), opts, nil) }()
		for try := 0; ; try++ {
			if _, err = gateway.Call(t.Context(), opts, gateway.Command{Verb: "status"}); err == nil {
				break
			}
			if try == 100 {
				t.Fatal(err)
			}
			time.Sleep(50 * time.Millisecond)
		}
		h.cede()
		if err := finishLeaving(t.Context(), h.laptop.env); err != nil {
			t.Fatal(err)
		}
		select {
		case err := <-ended:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(10 * time.Second):
			t.Error("the gateway of the hub is still running")
		}
	})
}

// The machine loses power between writing down who the next hub is and ceding: it is still the hub, and says so with a later term.
func TestAHubThatDidNotGetToCedeKeepsATerm(t *testing.T) {
	h := newHereTest(t)
	h.laptop.as(func() {
		list, err := machines.Of(h.laptop.env.Config).Reserves("")
		if err != nil {
			t.Fatal(err)
		}
		w := &hubMove{env: h.laptop.env, p: moveProgress{To: list[0], Term: 4}}
		err = w.beginLeaving()
		_, merr := machines.KeepMandate(machines.Mandate{Term: 4, Hub: list[0]})
		if err = errors.Join(err, merr); err != nil {
			t.Fatal(err)
		}
		for range 2 { // only once
			FinishLeaving(t.Context(), h.laptop.env.Config)
			if known, err := machines.KnownMandate(); err != nil || known.Term != 5 || known.Hub.ID != h.laptop.id() {
				t.Errorf("mandate = %+v %v", known, err)
			}
		}
		if p, _, err := readMove(); err != nil || p.State != moveFailed || p.Error == "" {
			t.Errorf("move = %+v %v", p, err)
		}
	})
	if err := h.pc.moveHere(); err != nil { // and it can be tried again
		t.Fatalf("%v\n%s", err, h.laptop.out)
	}
	h.isHub(h.pc, 6, h.develop(h.pc))
}

// The new hub changed its address before this machine finished handing over: it is the same hub.
func TestWhatFollowsCedingKnowsTheHubAtAnotherAddress(t *testing.T) {
	h := newHereTest(t)
	h.laptop.as(func() {
		h.cede()
		err := errors.Join(machines.ForgetHub(), h.laptop.env.Config.Update(func(c *config.Config) error {
			c.Hub.Addresses, c.Hub.Host = []string{h.pc.addr, "198.51.100.1"}, "198.51.100.1" // as saveAddress does
			return nil
		}), finishLeaving(t.Context(), h.laptop.env))
		if known, kerr := machines.KnownMandate(); err != nil || kerr != nil || known.Term != 1 || known.Hub.ID != h.pc.id() {
			t.Errorf("%+v %v %v", known, err, kerr)
		}
		if b, err := os.ReadFile(filepath.Join(h.laptop.home, ".ssh", "config")); err != nil || !strings.Contains(string(b), "HostName 198.51.100.1") {
			t.Errorf("git does not go to it: %s %v", b, err)
		}
	})
}

// What a change of hub sets aside of the mailbox expires where the new hub has it, and never where it may be the only one.
func TestTheMailboxSetAsideExpiresOnceCopied(t *testing.T) {
	h := newHereTest(t)
	left := &mailbox.Store{Root: filepath.FromSlash(h.pc.lay().Mailbox)} // of an earlier time as the hub, never copied
	if _, err := left.Add(mailbox.Inbox, mailbox.Text, "only-here", strings.NewReader("x")); err != nil {
		t.Fatal(err)
	}
	if err := h.pc.moveHere(); err != nil {
		t.Fatalf("%v\n%s", err, h.laptop.out)
	}
	later := time.Now().Add(cleanup.AsideMaxAge + time.Hour)
	if got := cleanup.Aside(h.laptop.lay(), later, false); len(got) != 1 {
		t.Errorf("on the machine that was the hub: %+v", got)
	}
	if got := cleanup.Aside(h.pc.lay(), later, false); len(got) != 0 || !strings.Contains(h.status(h.pc), "mailbox.before-") {
		t.Errorf("on the new hub it removed %+v; status: %s", got, h.status(h.pc))
	}
}
