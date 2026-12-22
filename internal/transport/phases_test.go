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

// Once the remote command runs, its stderr is its own: a progress line without a newline goes on at once (as without -v), and a
// remote program's "debug1:" line is kept; only ssh's closing lines go.
func TestPhasesLeaveTheRemoteStderrAlone(t *testing.T) {
	var rest bytes.Buffer
	p := newPhases(&rest)
	p.Write([]byte("debug1: Connection established.\r\ndebug1: Sending command: git clone x\r\n"))
	p.Write([]byte("Receiving objects:  50%\r"))
	if rest.String() != "Receiving objects:  50%\r" {
		t.Fatalf("progress held back: %q", rest.String())
	}
	p.Write([]byte("Receiving objects: 100%\r\ndebug1: my tool's own line\r\n"))
	p.Write([]byte("debug1: client_input_channel_req: channel 0 rtype exit-status reply 0\r\ndebug1: Exit status 0\r\n"))
	p.Write([]byte("Transferred: sent 1, received 2 bytes, in 0.1 seconds\r\n"))
	p.flush()
	if got := rest.String(); got != "Receiving objects:  50%\rReceiving objects: 100%\r\ndebug1: my tool's own line\r\n" {
		t.Fatalf("%q", got)
	}
}

// What is kept of stderr to classify a failure is bounded, and it is the end.
func TestLockedBufferKeepsTheTail(t *testing.T) {
	var l lockedBuffer
	for range 3 * stderrKept / 10 {
		l.Write([]byte("0123456789"))
	}
	l.Write([]byte("Permission denied (publickey)."))
	if s := l.String(); len(s) > 2*stderrKept || !strings.HasSuffix(s, "Permission denied (publickey).") {
		t.Fatalf("len %d", len(s))
	}
}

// Without -v gitsi adds nothing to ssh's arguments; with it, -v goes before the target, never after it.
func TestRunArgsAddVerboseOnlyWhenTracing(t *testing.T) {
	s := &SSHExec{Host: "192.0.2.10", User: "u"}
	if slices.Contains(s.runArgs(s.way(), "echo hi"), "-v") {
		t.Fatal("-v without a trace")
	}
	s.Trace = func(string) {}
	a := s.runArgs(s.way(), "echo hi")
	if v, end := slices.Index(a, "-v"), slices.Index(a, endOfOptions); v < 0 || v > end {
		t.Fatalf("%v", a)
	}
}

// A tunnel is open when ssh says so, not when it starts, and its -v lines do not pile up in what is classified.
func TestPhasesTellWhenATunnelOpens(t *testing.T) {
	var rest strings.Builder
	p := newPhases(&rest)
	opened := 0
	p.open = func() { opened++ }
	_, _ = p.Write([]byte("OpenSSH_9.5p1\ndebug1: Connecting\nAuthenticated to hub\ndebug1: Local forwarding listening on 127.0.0.1 port 5432.\n"))
	if opened != 0 {
		t.Fatal("authenticated is not open yet")
	}
	_, _ = p.Write([]byte("debug1: Entering interactive session.\r\ndebug1: Connection to port 5432 forwarding\nclient_loop: send disconnect: Connection reset\nTransferred: sent 1\n"))
	if opened != 1 || rest.String() != "client_loop: send disconnect: Connection reset\n" {
		t.Fatalf("opened %d, rest %q", opened, rest.String())
	}
}
