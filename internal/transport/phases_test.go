package transport

import (
	"bytes"
	"io"
	"slices"
	"strings"
	"testing"
	"time"
)

// With gitsi -v, ssh's -v chatter is turned into milestones and never reaches what is classified or shown: a failure still
// reads "Permission denied" and nothing else.
func TestPhasesTimeMilestonesAndKeepOnlyRealStderr(t *testing.T) {
	var rest bytes.Buffer
	p := newPhases(&rest)
	feed := func(s string) {
		time.Sleep(5 * time.Millisecond)
		p.Write([]byte(s))
	}
	feed("OpenSSH_for_Windows_9.5p1, LibreSSL 3.8.2\r\ndebug1: Connecting to 192.0.2.10 [192.0.2.10] port 22.\r\n")
	feed("debug1: Connection established.\r\n")
	feed("Authenticated to 192.0.2.10 ([192.0.2.10]:22) using \"publickey\".\r\n")
	feed("debug1: Sending comm") // a line split across writes
	feed("and: echo hi\r\n")
	time.Sleep(5 * time.Millisecond)
	p.output(io.Discard).Write([]byte("hi"))
	feed("Transferred: sent 2936, received 3064 bytes, in 0.1 seconds\r\nBytes per second: sent 1.0, received 1.0\r\n")
	feed("user@192.0.2.10: Permission denied (publickey).") // no newline: only flush passes it on
	p.flush()

	if got := rest.String(); got != "user@192.0.2.10: Permission denied (publickey)." {
		t.Fatalf("only the real stderr must pass: %q", got)
	}
	s := p.String()
	var order []time.Duration
	for _, d := range []time.Duration{p.connected, p.authed, p.sent, p.first} {
		if d == 0 {
			t.Fatalf("a milestone is missing: %s", s)
		}
		order = append(order, d)
	}
	if !slices.IsSorted(order) || !strings.HasPrefix(s, "connected ") || !strings.Contains(s, ", output ") {
		t.Fatalf("milestones out of order or badly written: %s", s)
	}
}

// Without -v gitsi adds nothing to ssh's arguments; with it, -v goes before the target, never after it.
func TestRunArgsAddVerboseOnlyWhenTracing(t *testing.T) {
	s := &SSHExec{Host: "192.0.2.10", User: "u"}
	if slices.Contains(s.runArgs("echo hi"), "-v") {
		t.Fatal("-v without a trace")
	}
	s.Trace = func(string) {}
	a := s.runArgs("echo hi")
	if v, end := slices.Index(a, "-v"), slices.Index(a, endOfOptions); v < 0 || v > end {
		t.Fatalf("%v", a)
	}
}
