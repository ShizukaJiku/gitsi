package agentcmd

import (
	"context"
	"io"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/ShizukaJiku/gitsi/internal/agentexec"
)

func TestJSONKeepsTheFirst4MiB(t *testing.T) {
	c := &capped{}
	if _, err := io.WriteString(c, strings.Repeat("x", 4<<20-1)+"\u00f1"); err != nil {
		t.Fatal(err)
	}
	if !c.cut || c.Len() != 4<<20-1 || !utf8.ValidString(c.String()) {
		t.Fatalf("cut=%v len=%d", c.cut, c.Len())
	}
}

// An output line without a newline is shown once it passes 4 KiB.
func TestUnfinishedLineIsFlushed(t *testing.T) {
	for length, shown := range map[int]bool{4 << 10: false, 4<<10 + 1: true} {
		var out strings.Builder
		s := &screen{out: &out}
		s.show(1, agentexec.Event{Type: agentexec.EventOut, Data: strings.Repeat("x", length)})
		if (out.Len() > 0) != shown {
			t.Errorf("%d characters: shown = %v", length, out.Len() > 0)
		}
	}
}

func TestRunDefaultTimeoutIsTenMinutes(t *testing.T) {
	prev := runOnEdge
	t.Cleanup(func() { runOnEdge = prev })
	var sent agentexec.Request
	runOnEdge = func(_ context.Context, _, _ string, req agentexec.Request, _ func(agentexec.Event)) (string, agentexec.Event, error) {
		sent = req
		return "me@edge", agentexec.Event{}, nil
	}
	env, _, _ := hubEnv()
	if err := agentRun(t, env, "whoami"); err != nil {
		t.Fatal(err)
	}
	if sent.TimeoutMS != (10 * time.Minute).Milliseconds() {
		t.Fatalf("timeout %d ms", sent.TimeoutMS)
	}
}
