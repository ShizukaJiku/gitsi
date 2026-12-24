package drop

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/fault"
	"github.com/ShizukaJiku/gitsi/internal/fsx"
	"github.com/ShizukaJiku/gitsi/internal/machines"
	"github.com/ShizukaJiku/gitsi/internal/mailbox"
	"github.com/ShizukaJiku/gitsi/internal/mailview"
	"github.com/ShizukaJiku/gitsi/internal/module"
)

var errOff = &fault.Error{Kind: fault.Unreachable, Msg: "could not connect to the hub"}

// off returns the module with a hub that fails with err.
func (r *rig) off(err error) mod {
	m := r.m
	m.open = func(context.Context, *module.Env) (*session, error) { return nil, err }
	return m
}

func (r *rig) send(m mod, args ...string) (string, error) {
	r.t.Helper()
	r.eOut.Reset()
	err := m.send(r.t.Context(), r.edge, args)
	return r.eOut.String(), err
}

// waiting are the names of what waits on the edge.
func (r *rig) waiting() string {
	r.t.Helper()
	st, err := mailview.Unsent()
	if err != nil {
		r.t.Fatal(err)
	}
	return r.names(st, mailbox.Outbox)
}

func (r *rig) names(st *mailbox.Store, box mailbox.Box) string {
	r.t.Helper()
	items, err := st.List(box)
	if err != nil {
		r.t.Fatal(err)
	}
	var names []string
	for _, it := range items {
		names = append(names, it.Name)
	}
	return strings.Join(names, " ")
}

func TestWhatIsSentWithoutAHubWaitsAndGoesLater(t *testing.T) {
	r := newRig(t)
	p := r.file("report.txt", "as it was")
	r.file("proj/sub/b.txt", "B")
	out, err := r.send(r.off(errOff), p, filepath.Join(r.home, "src", "proj"))
	if err != nil || !strings.Contains(out, "Kept here: report.txt") || !strings.Contains(out, "Not sent yet") || strings.Contains(out, "Sent:") || r.waiting() != "report.txt proj" {
		t.Fatalf("%v %q\n%s", err, r.waiting(), out)
	}
	if row, _, err := Unsent(t.Context(), r.edge); err != nil || !strings.HasPrefix(row, "2 not sent yet") {
		t.Errorf("status: %q %v", row, err)
	}
	r.file("report.txt", "changed later") // what goes is what was sent

	if _, err := r.send(r.off(errOff), "-queued"); !errors.Is(err, errOff) || r.waiting() != "report.txt proj" {
		t.Fatalf("still off: %v %q", err, r.waiting())
	}
	out, err = r.send(r.m, "-text", "hello", "-name", "note.txt") // any send takes the rest along
	if err != nil || strings.Count(out, "Sent: ") != 3 || r.waiting() != "" {
		t.Fatalf("%v %q\n%s", err, r.waiting(), out)
	}
	if got := r.names(store(r.hubEnv.Config), mailbox.Inbox); got != "note.txt report.txt proj" {
		t.Fatalf("on the hub: %q", got)
	}
	dest := filepath.Join(r.home, "in")
	if err := r.m.take(t.Context(), r.hubEnv, []string{"-dir", dest}); err != nil {
		t.Fatal(err)
	}
	if readFile(t, filepath.Join(dest, "report.txt")) != "as it was" || readFile(t, filepath.Join(dest, "proj", "sub", "b.txt")) != "B" {
		t.Error("different content")
	}
	if out, err := r.send(r.off(errOff), "-queued"); err != nil || !strings.Contains(out, "Nothing waits") {
		t.Errorf("with nothing to send the hub is not asked: %v %s", err, out)
	}
	if row, data, err := Unsent(t.Context(), r.edge); row != "" || data != nil || err != nil {
		t.Errorf("status with nothing: %q %v", row, err)
	}
}

// Only a hub that does not answer is worth waiting for.
func TestOtherFailuresKeepNothing(t *testing.T) {
	r := newRig(t)
	if _, err := r.send(r.off(&fault.Error{Kind: fault.HostKey, Msg: "another key"}), "-text", "x"); err == nil || r.waiting() != "" {
		t.Errorf("another host key: %v %q", err, r.waiting())
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := r.off(errOff).send(ctx, r.edge, []string{"-text", "x"}); err == nil || r.waiting() != "" {
		t.Errorf("Ctrl+C: %v %q", err, r.waiting())
	}
}

func TestTheHubThatMovedIsSaid(t *testing.T) {
	r := newRig(t)
	r.edge.Follow = func(context.Context, *config.Config, error) (string, error) {
		if r.waiting() != "text.txt" {
			t.Error("it looks for the hub before the item is safe")
		}
		return "pc", nil
	}
	if out, err := r.send(r.off(errOff), "-text", "x"); err != nil || !strings.Contains(out, "the hub is pc now") {
		t.Errorf("%v\n%s", err, out)
	}
}

func TestWhatTheHubRefusesStaysAndDoesNotStopTheRest(t *testing.T) {
	r := newRig(t)
	off := r.off(errOff)
	for _, args := range [][]string{{"-to", "ana@pc", "-text", "a", "-name", "a.txt"}, {"-text", "b", "-name", "b.txt"}} { // the hub does not share its mailbox
		if _, err := r.send(off, args...); err != nil {
			t.Fatal(err)
		}
	}
	if out, err := r.send(r.m, "-queued"); err == nil || !strings.Contains(err.Error(), "a.txt") || !strings.Contains(out, "Sent: b.txt") || r.waiting() != "a.txt" {
		t.Fatalf("%v %q\n%s", err, r.waiting(), out)
	}
	if out, err := r.send(r.m, "-text", "c", "-name", "c.txt"); err != nil || !strings.Contains(out, "Sent: c.txt") || !strings.Contains(out, "still here") {
		t.Fatalf("what was asked for was done: %v\n%s", err, out)
	}
	if out, err := r.send(off, "-queued", "-list"); err != nil || !strings.Contains(out, "[1] ") || !strings.Contains(out, "a.txt") {
		t.Fatalf("%v\n%s", err, out)
	}
	if _, err := r.send(off, "-queued", "-rm", "9"); err == nil || r.waiting() != "a.txt" {
		t.Fatalf("no such item: %v", err)
	}
	if out, err := r.send(off, "-queued", "-rm", "1"); err != nil || !strings.Contains(out, "Discarded") || r.waiting() != "" {
		t.Fatalf("%v\n%s", err, out)
	}
	for _, args := range [][]string{{"-list"}, {"-rm", "1"}, {"-queued", "1"}, {"-queued", "-rm"}, {"-queued", "-text", "x"}, {"-queued", "-list", "-rm", "1"}} {
		if _, err := r.send(off, args...); err == nil || !strings.Contains(err.Error(), "-queued") {
			t.Errorf("%v: %v", args, err)
		}
	}
}

// The machine became the hub with something waiting: it leaves it for the edges.
func TestWhatWaitsIsLeftForTheEdgesOnceThisIsTheHub(t *testing.T) {
	r := newRig(t)
	if _, err := r.send(r.off(errOff), "-text", "x"); err != nil {
		t.Fatal(err)
	}
	if err := r.off(errOff).send(t.Context(), r.hubEnv, []string{"-queued"}); err != nil || r.waiting() != "" {
		t.Fatalf("%v %q", err, r.waiting())
	}
	if got := r.names(store(r.hubEnv.Config), mailbox.Outbox); got != "text.txt" {
		t.Errorf("the outbox: %q", got)
	}
}

func TestOnlyOneGitsiSendsWhatWaits(t *testing.T) {
	r := newRig(t)
	if _, err := r.send(r.off(errOff), "-text", "x"); err != nil {
		t.Fatal(err)
	}
	st, _ := mailview.Unsent()
	release, err := fsx.Lock(filepath.Join(st.Root, "sending.lock"), 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.send(r.m, "-queued"); !errors.Is(err, errSending) {
		t.Errorf("%v", err)
	}
	if out, err := r.send(r.m, "-text", "y", "-name", "y.txt"); err != nil || strings.Contains(out, "still here") {
		t.Errorf("%v\n%s", err, out)
	}
	release()
	if _, err := r.send(r.m, "-queued"); err != nil || r.waiting() != "" {
		t.Errorf("%v %q", err, r.waiting())
	}
}

// The same content sent again: whom it is for now is what counts, not whom it was for when it was left waiting.
func TestSendingAgainReplacesWhatWaited(t *testing.T) {
	r := newRig(t)
	r.hubEnv.Config.Mailbox.Shared = true
	r.hubEnv.Config.Edges = []config.Edge{{Name: "ana@pc"}, {Name: "bob@pc"}}
	if _, err := r.send(r.off(errOff), "-to", "ana@pc", "-text", "a", "-name", "a.txt"); err != nil {
		t.Fatal(err)
	}
	if out, err := r.send(r.m, "-to", "bob@pc", "-text", "a", "-name", "a.txt"); err != nil || strings.Count(out, "Sent: ") != 1 || !strings.Contains(out, "replaces it") || r.waiting() != "" {
		t.Fatalf("%v %q\n%s", err, r.waiting(), out)
	}
	items, err := store(r.hubEnv.Config).List(mailbox.Inbox)
	if shared, _ := store(r.hubEnv.Config).List(mailbox.Outbox); len(shared) > 0 {
		items = append(items, shared...)
	}
	if err != nil || len(items) != 1 || strings.Join(items[0].To, " ") != "bob@pc" {
		t.Fatalf("%v %+v", err, items)
	}
}

// Neither a copy damaged here nor one the hub refuses halfway, which spends the session, stops the ones behind.
func TestABadItemDoesNotStopTheOnesBehind(t *testing.T) {
	for name, spoil := range map[string]func(*testing.T, *rig, *mailbox.Store, mailbox.Item){
		"gone": func(t *testing.T, _ *rig, st *mailbox.Store, it mailbox.Item) {
			if err := os.Remove(filepath.Join(st.Root, "outbox", it.ID, "data")); err != nil {
				t.Fatal(err)
			}
		},
		"cut short": func(t *testing.T, _ *rig, st *mailbox.Store, it mailbox.Item) {
			if err := os.Truncate(filepath.Join(st.Root, "outbox", it.ID, "data"), 1); err != nil {
				t.Fatal(err)
			}
		},
		"refused halfway": func(t *testing.T, r *rig, _ *mailbox.Store, it mailbox.Item) {
			if os.Getuid() == 0 {
				t.Skip("root writes to a read-only file")
			}
			hub := store(r.hubEnv.Config)
			it.From = mailview.Me() // who uploads it
			if _, _, err := hub.Begin(mailbox.Inbox, it); err != nil {
				t.Fatal(err)
			}
			part := filepath.Join(hub.Root, "inbox", ".part-"+mailbox.PartName(it), "data")
			if err := os.Chmod(part, 0o400); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(part, 0o600) })
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			for _, n := range []string{"bad.txt", "good.txt"} {
				if _, err := r.send(r.off(errOff), "-text", "this is "+n, "-name", n); err != nil {
					t.Fatal(err)
				}
			}
			st, _ := mailview.Unsent()
			items, err := st.List(mailbox.Outbox)
			if err != nil || len(items) != 2 || items[0].Name != "bad.txt" {
				t.Fatalf("%v %+v", err, items)
			}
			spoil(t, r, st, items[0])
			if out, err := r.send(r.m, "-queued"); err == nil || !strings.Contains(err.Error(), "bad.txt") || !strings.Contains(out, "Sent: good.txt") {
				t.Errorf("%v\n%s", err, out)
			}
			if r.waiting() != "bad.txt" {
				t.Errorf("waiting: %q", r.waiting())
			}
		})
	}
}

// What waited for the hub is for the machine that was the hub, once the one that kept it takes its place.
func TestWhatWaitedForTheHubGoesToTheOneThatWas(t *testing.T) {
	for shared, want := range map[bool]string{true: "[ana@OLD]", false: "[]"} {
		t.Run(want, func(t *testing.T) {
			r := newRig(t)
			if _, err := r.send(r.off(errOff), "-to", "hub", r.file("notes.txt", "x")); err != nil || r.waiting() != "notes.txt" {
				t.Fatalf("%v %q", err, r.waiting())
			}
			r.edge.Config.Role, r.edge.Config.Mailbox.Shared = config.RoleHub, shared
			r.edge.Config.Edges = []config.Edge{{Name: "ana@OLD"}}
			self, err := machines.LocalID()
			if err != nil {
				t.Fatal(err)
			}
			old := machines.Machine{ID: strings.Repeat("a", 32), Name: "ana@OLD"}
			if err := machines.Of(r.edge.Config).KeepCopy(self, func(c *machines.Copy) { c.From = old }); err != nil {
				t.Fatal(err)
			}
			if out, err := r.send(r.m, "-queued"); err != nil || r.waiting() != "" {
				t.Fatalf("%v %q\n%s", err, r.waiting(), out)
			}
			items, err := mailview.Store(r.edge.Config).List(mailbox.Outbox)
			if err != nil || len(items) != 1 || fmt.Sprint(items[0].To) != want {
				t.Fatalf("%+v %v", items, err)
			}
		})
	}
}
