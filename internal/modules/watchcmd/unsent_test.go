package watchcmd

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/mailbox"
	"github.com/ShizukaJiku/gitsi/internal/mailview"
)

func TestWatchSendsWhatWaitsOnceTheHubAnswers(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	s, out, _, saved := followSession(t)
	var calls []string
	var fail error
	old := runSelf
	t.Cleanup(func() { runSelf = old })
	runSelf = func(_ context.Context, _ string, args ...string) (string, string, error) {
		calls = append(calls, strings.Join(args, " "))
		return "Sent: a.txt\n", "a.txt: refused\n", fail
	}
	tick := func() int { s.sendUnsent(t.Context()); s.bg.Wait(); return len(calls) }

	s.connected, saved.Policy.AllowSend = true, true
	if tick() != 0 {
		t.Fatal("nothing waits")
	}
	st, err := mailview.Unsent()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Add(mailbox.Outbox, mailbox.Text, "a.txt", strings.NewReader("a")); err != nil {
		t.Fatal(err)
	}
	s.connected = false
	if tick() != 0 {
		t.Fatal("the hub does not answer")
	}
	s.connected, saved.Policy.AllowSend = true, false
	if tick() != 0 {
		t.Fatal("sending was turned off")
	}
	saved.Policy.AllowSend, fail = true, errors.New("exit status 1")
	if tick() != 1 || calls[0] != "send -queued" || !strings.Contains(out.String(), "Sent: a.txt") || !strings.Contains(out.String(), "a.txt: refused") {
		t.Fatalf("%v\n%s", calls, out)
	}
	if tick() != 1 {
		t.Fatal("what was refused is tried again at once")
	}
	s.sendAfter.Store(0)
	if tick() != 2 {
		t.Fatal("it is never tried again")
	}
}
