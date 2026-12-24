package watch

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/machines"
)

func (w *world) listening(t *testing.T) {
	t.Helper()
	waitFor(t, "the first state is saved", func() bool {
		b, err := os.ReadFile(w.client.StatePath)
		return err == nil && len(b) > 0
	})
}

// The id of an outbox item comes from its content: the same thing sent again has the one it had.
func TestAnItemSentAgainIsAnnouncedAgain(t *testing.T) {
	w := newWorld(t)
	other := OutboxItem{ID: "4444444444444444", Kind: "file", Name: "other.zip", To: []string{"u@OTHER"}}
	w.src.set(func(s *fakeSource) { s.outbox = []OutboxItem{other} })
	stop := w.run(t)
	w.listening(t)
	item := OutboxItem{ID: "3333333333333333", Kind: "text", Name: "report.txt", Size: 5}
	times := func(name string, n int) {
		t.Helper()
		waitFor(t, name, func() bool { return strings.Count(w.out.String(), name) == n })
	}
	w.src.set(func(s *fakeSource) { s.outbox = append(s.outbox, item) })
	times("report.txt", 1)
	w.src.set(func(s *fakeSource) { s.outbox = []OutboxItem{other} }) // taken
	time.Sleep(60 * time.Millisecond)
	w.src.set(func(s *fakeSource) { s.outbox = append(s.outbox, item) })
	times("report.txt", 2)
	// one that was for another machine when this one connected for the first time
	other.To = nil
	w.src.set(func(s *fakeSource) { s.outbox = []OutboxItem{other} })
	times("other.zip", 1)
	stop()

	// report.txt left: the edge does not keep it either
	run := w.run(t)
	waitFor(t, "the state without what is gone", func() bool {
		b, _ := os.ReadFile(w.client.StatePath)
		return !strings.Contains(string(b), item.ID) && strings.Contains(string(b), other.ID)
	})
	w.src.set(func(s *fakeSource) { s.outbox = append(s.outbox, item) })
	times("report.txt", 3)
	run()
	if n := strings.Count(w.out.String(), "other.zip"); n != 1 {
		t.Fatalf("announced %d times:\n%s", n, w.out)
	}
}

func TestJobsAreNotForgottenWhileTheirFolderIsAway(t *testing.T) {
	w := newWorld(t)
	w.src.set(func(s *fakeSource) { s.jobs["cccccccc"] = "0" })
	stop := w.run(t)
	w.listening(t)
	stop()
	jobs := func(m map[string]string) { w.src.set(func(s *fakeSource) { s.jobs = m }) }
	jobs(nil)
	w.run(t)
	time.Sleep(60 * time.Millisecond)
	jobs(map[string]string{"cccccccc": "0", "dddddddd": "0"})
	waitFor(t, "the new one", func() bool { return strings.Contains(w.out.String(), "job dddddddd") })
	if s := w.out.String(); strings.Contains(s, "cccccccc") {
		t.Fatalf("an old job is news:\n%s", s)
	}
}

func TestWhatIsKnownIsOfOneHub(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	save := &Client{StatePath: path}
	save.save(state{Heads: map[string]string{"shop.git main": "1"}}) // by 5.3.0
	for _, c := range []struct {
		hub   string
		first bool
	}{{"", false}, {"two", true}} {
		st, first := (&Client{StatePath: path, Hub: c.hub}).load()
		if first != c.first || st.Hub != c.hub {
			t.Errorf("%s: %+v %v", c.hub, st, first)
		}
		save.save(st)
	}
}

func TestALongReactionDoesNotEndTheSession(t *testing.T) {
	w := newWorld(t)
	var jobs atomic.Int32
	w.client.React = func(_ context.Context, e Event) bool {
		switch e.Type {
		case EvOutbox:
			time.Sleep(w.client.Dead + 100*time.Millisecond)
		case EvJobDone:
			jobs.Add(1)
		}
		return false
	}
	w.run(t)
	w.listening(t)
	for _, id := range []string{"1111111111111111", "2222222222222222", "3333333333333333"} {
		w.src.set(func(s *fakeSource) { s.outbox = append(s.outbox, OutboxItem{ID: id, Kind: "file", Name: id}) })
		waitFor(t, id, func() bool { return strings.Contains(w.out.String(), "arrived in the outbox: "+id) })
	}
	w.src.set(func(s *fakeSource) { s.jobs["cccccccc"] = "0" })
	waitFor(t, "the reaction to a job", func() bool { return jobs.Load() == 1 })
	if s := w.out.String(); strings.Contains(s, "no news from the hub") {
		t.Fatalf("a healthy session ended:\n%s", s)
	}
}

func TestAutomaticUpdatesTurnedOnInstallWhatWasAnnounced(t *testing.T) {
	w := newWorld(t)
	var auto atomic.Bool
	var told, installed atomic.Int32
	w.client.AutoUpdate = auto.Load
	w.client.React = func(_ context.Context, e Event) bool {
		if e.Type == EvUpdate {
			if auto.Load() {
				installed.Add(1)
			}
			told.Add(1)
		}
		return false
	}
	w.run(t)
	w.listening(t)
	w.src.set(func(s *fakeSource) { s.sha, s.ver = shaB, "0.5.3" })
	waitFor(t, "the notice", func() bool { return told.Load() == 1 }) // and what it did about it
	auto.Store(true)
	waitFor(t, "the install", func() bool { return installed.Load() == 1 })
	time.Sleep(120 * time.Millisecond) // several pings
	if n := installed.Load(); n != 1 {
		t.Fatalf("tried %d times", n)
	}
}

func TestReservesThatWereNotSavedAreTriedAgain(t *testing.T) {
	w := newWorld(t)
	w.hubH.Reserves = func(string) ([]machines.Machine, error) { return nil, nil }
	var tries atomic.Int32
	w.client.Reserves = func([]machines.Machine) ([]string, error) {
		if tries.Add(1) < 3 {
			return []string{"pc can become the hub"}, errors.New("in use")
		}
		return []string{"pc can become the hub"}, nil
	}
	w.run(t)
	waitFor(t, "it is saved", func() bool { return tries.Load() == 3 })
	time.Sleep(120 * time.Millisecond)
	if n := tries.Load(); n != 3 || strings.Count(w.out.String(), "could not be saved") != 1 || strings.Count(w.out.String(), "pc can become") != 1 {
		t.Fatalf("%d tries\n%s", n, w.out)
	}
}

func TestAnOldSessionDoesNotHideTheNewOne(t *testing.T) {
	h := &Handler{StateDir: t.TempDir()}
	old := EdgeState{Edge: "EDGE-1", User: "u", Since: time.Now().Add(-time.Hour), Connected: true}
	h.saveState(old)
	if last, err := h.lastState(old); err != nil || last.Since.After(old.Since) {
		t.Fatalf("its own state looks like a later one: %+v %v", last, err)
	}
	h.saveState(EdgeState{Edge: "EDGE-1", User: "u", Since: time.Now(), Connected: true})
	if last, err := h.lastState(old); err != nil || !last.Since.After(old.Since) {
		t.Fatalf("%+v %v", last, err)
	}
}

type unreadable struct{ *fakeSource }

func (unreadable) Outbox() ([]OutboxItem, error) { return nil, errors.New("locked") }

func TestABaselineThatCannotBeReadIsAskedAgain(t *testing.T) {
	s := (&Handler{Source: unreadable{&fakeSource{}}}).newSession(Request{Edge: "e", User: "u", First: true}, &syncBuf{})
	if err := s.baseline(); err == nil {
		t.Fatal("what exists would be news on the next look")
	}
}

func TestBranchNames(t *testing.T) {
	commit := strings.Repeat("a", 40)
	src := &fakeSource{heads: map[string]string{"shop/fix/#12": commit, "shop/añadir-pago": commit, "shop/main": commit}}
	for _, any := range []bool{true, false} {
		s := (&Handler{Source: src}).newSession(Request{Edge: "e", User: "u", AnyBranch: any}, &syncBuf{})
		if got, err := s.heads(); err != nil || (len(got) == 3) != any || got["shop/main"] == "" {
			t.Errorf("any=%v: %v %v", any, got, err)
		}
	}
	for branch, ok := range map[string]bool{"fix/#12": true, "añadir-pago": true, "main.lock": false, "-x": false, "a b": false, "a;b": false} {
		if (Event{Type: EvRepo, Repo: "shop", Branch: branch, Commit: commit}).Valid() != ok {
			t.Errorf("%q: want %v", branch, ok)
		}
	}
}

func TestFSSourceLeavesOutWhatIsBeingWritten(t *testing.T) {
	root := t.TempDir()
	write := func(path, text string) {
		t.Helper()
		path = filepath.Join(root, path)
		if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o700), os.WriteFile(path, []byte(text), 0o600)); err != nil {
			t.Fatal(err)
		}
	}
	a, b := strings.Repeat("a", 40), strings.Repeat("b", 40)
	write("repos/shop.git/packed-refs", "# pack-refs with: peeled fully-peeled sorted \n"+a+" refs/heads/main\n"+a+" refs/heads/half\n"+a+" refs/heads/old\n")
	write("repos/shop.git/refs/heads/main", b+"\n")
	write("repos/shop.git/refs/heads/main.lock", a+"\n")
	write("repos/shop.git/refs/heads/half", "")
	write("jobs/cccccccc/exit", "")
	write("jobs/dddddddd/exit", "0")
	s := &FSSource{ReposDir: filepath.Join(root, "repos"), JobsDir: filepath.Join(root, "jobs")}
	heads, err := s.Heads()
	if got, _ := json.Marshal(heads); err != nil || string(got) != `{"shop/main":"`+b+`","shop/old":"`+a+`"}` {
		t.Errorf("%s %v", got, err)
	}
	if jobs, err := s.FinishedJobs(); err != nil || len(jobs) != 1 || jobs["dddddddd"] != "0" {
		t.Errorf("%v %v", jobs, err)
	}
}

// While a reaction lasts the session goes on, and one that watch leaves undone when it stops is announced to the next watch.
func TestAReactionLeftUndoneIsNewsAgain(t *testing.T) {
	w := newWorld(t)
	started := make(chan struct{}, 9)
	w.client.React = func(ctx context.Context, e Event) bool {
		started <- struct{}{}
		<-ctx.Done()
		return false
	}
	stop := w.run(t)
	waitFor(t, "hello", func() bool { return strings.Contains(w.out.String(), "listening to the hub") })
	time.Sleep(60 * time.Millisecond)
	w.src.set(func(s *fakeSource) { s.heads = map[string]string{"proy/main": c1} })
	<-started
	w.src.set(func(s *fakeSource) { s.heads = map[string]string{"proy/main": c1, "proy/other": c2} })
	waitFor(t, "a notice during the reaction", func() bool { return strings.Contains(w.out.String(), "branch other") })
	stop()
	w.out = &syncBuf{}
	w.client.Out = w.out
	stop = w.run(t)
	waitFor(t, "both again", func() bool {
		return strings.Contains(w.out.String(), "branch main") && strings.Contains(w.out.String(), "branch other")
	})
	stop()
}

// A watch that was killed never tidied up: what it had announced without reacting to it is asked for again.
func TestAKilledWatchLosesNoReaction(t *testing.T) {
	c := &Client{Out: &syncBuf{}, StatePath: filepath.Join(t.TempDir(), "state.json"), away: true,
		React: func(context.Context, Event) bool { t.Error("reacted without a hub"); return false }}
	st := state{Heads: map[string]string{}}
	c.handle(t.Context(), Event{Type: EvRepo, Repo: "proy", Branch: "main", Commit: c1}, &st)
	c.handle(t.Context(), Event{Type: EvUpdate, SHA256: shaA}, &st)
	c.handle(t.Context(), Event{Type: EvJobDone, ID: "0000000a"}, &st)
	c.reactions.Wait()
	next := &Client{Out: c.Out, StatePath: c.StatePath}
	next.unreact()
	got, first := next.load()
	if first || len(got.Heads)+len(got.Jobs)+len(got.Pending) != 0 || got.Tried+got.Announced != "" {
		t.Fatalf("%+v", got)
	}
}

// Reactions wait for the hub, and go on in the next session.
func TestReactionsWaitForASession(t *testing.T) {
	ran := make(chan string, 9)
	c := &Client{Out: &syncBuf{}, StatePath: filepath.Join(t.TempDir(), "state.json"), away: true,
		React: func(_ context.Context, e Event) bool { ran <- e.ID; return false }}
	st := state{Heads: map[string]string{}}
	c.handle(t.Context(), Event{Type: EvOutbox, ID: "0000000a"}, &st)
	c.connected(t.Context(), true)
	c.reactions.Wait()
	if got, _ := c.load(); len(ran) != 1 || len(got.Pending) != 0 || len(got.Outbox) != 1 {
		t.Fatalf("ran %d, %+v", len(ran), got)
	}
}
