package transport

import (
	"bytes"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"
)

// sshPhases times what ssh -v reports while a command runs (gitsi -v): TCP connection, authentication, the remote command's
// start and its first output, so a slow operation shows where the time went. It reads ssh's stderr and passes on only what is
// not -v's own chatter, so error classification and the messages users see stay the same. It never records the lines.
type sshPhases struct {
	start time.Time
	next  io.Writer // where the other lines go

	mu                             sync.Mutex
	line                           []byte // the start of a line that may still be ssh's own
	passing                        bool   // the current line is not ssh's: the rest of it goes straight on
	running                        bool   // ssh sent the remote command (a duration can be 0 on a coarse clock)
	open                           func() // called when ssh's forwards are listening; may be nil (tunnels only)
	connected, authed, sent, first time.Duration
}

func newPhases(next io.Writer) *sshPhases { return &sshPhases{start: time.Now(), next: next} }

// verboseOnly are the prefixes of ssh's -v lines before the remote command starts: nothing else writes then.
var verboseOnly = []string{"debug1: ", "OpenSSH_", "Authenticated to ", "Transferred: ", "Bytes per second: "}

// afterCommand are the shapes of the -v lines ssh still writes once the remote command runs and shares the pipe with it: only
// these go, so a remote program's own "debug1: ..." line is kept.
// shortcut: a remote line that starts exactly like one of these is dropped too (with -v only); ssh -E with a log file would
// separate them fully, if that ever matters.
var afterCommand = []string{"debug1: client_", "debug1: channel ", "debug1: Exit status", "debug1: fd ", "debug1: pledge",
	"debug1: Remote: ", "debug1: rekey", "debug1: SSH2_MSG_", "debug1: kex", "debug1: expecting ", "debug1: Server host key",
	"debug1: compress ", "debug1: Killed by signal", "debug1: Received ", "debug1: Sending ", "debug1: Requesting ",
	"debug1: Entering ", "debug1: hostkeys", "debug1: load_hostkeys", "debug1: update_known_hosts", "debug1: Host '",
	"Transferred: ", "Bytes per second: "}

// own are the prefixes of ssh's lines at this point of the run (the lock is held).
func (p *sshPhases) own() []string {
	if !p.running {
		return verboseOnly
	}
	return afterCommand
}

// Write holds back only what may still be one of ssh's lines; anything else (a progress line ending in \r, a prompt) goes on
// at once, as without -v.
func (p *sshPhases) Write(b []byte) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	n := len(b)
	for len(b) > 0 {
		if p.passing {
			i := bytes.IndexByte(b, '\n')
			if i < 0 {
				_, _ = p.next.Write(b)
				break
			}
			_, _ = p.next.Write(b[:i+1])
			b, p.passing = b[i+1:], false
			continue
		}
		line, rest, complete := bytes.Cut(b, []byte{'\n'})
		p.line = append(p.line, line...)
		if complete {
			p.take(string(p.line) + "\n")
			p.line, b = p.line[:0], rest
			continue
		}
		if !p.mayBeOwn(string(p.line)) {
			_, _ = p.next.Write(p.line)
			p.line, p.passing = p.line[:0], true
		}
		break
	}
	return n, nil
}

// mayBeOwn reports whether a line that starts like this may still be one of ssh's (the lock is held).
func (p *sshPhases) mayBeOwn(start string) bool {
	for _, v := range p.own() {
		if strings.HasPrefix(v, start) || strings.HasPrefix(start, v) {
			return true
		}
	}
	return false
}

// take handles one whole line (the lock is held).
func (p *sshPhases) take(line string) {
	at := time.Since(p.start)
	drop := false // decided before "Sending command" changes the set
	for _, v := range p.own() {
		drop = drop || strings.HasPrefix(line, v)
	}
	mark := func(d *time.Duration) {
		if *d == 0 {
			*d = at
		}
	}
	switch t := strings.TrimRight(line, "\r\n"); {
	case strings.HasPrefix(t, "debug1: Connection established"):
		mark(&p.connected)
	case strings.HasPrefix(t, "Authenticated to "):
		mark(&p.authed)
	case strings.HasPrefix(t, "debug1: Sending command"), strings.HasPrefix(t, "debug1: Sending subsystem"):
		mark(&p.sent)
		p.running = true
	case strings.HasPrefix(t, "debug1: Entering interactive session") && p.open != nil:
		p.open() // ssh ends before this line when it cannot listen on a port (ExitOnForwardFailure)
	}
	if !drop {
		_, _ = io.WriteString(p.next, line)
	}
}

// flush passes on a last line without a newline. Call it once the process ended, before reading what next received.
func (p *sshPhases) flush() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.line) > 0 {
		p.take(string(p.line))
		p.line = nil
	}
}

// output wraps the command's stdout to time its first byte.
func (p *sshPhases) output(w io.Writer) io.Writer {
	return writerFunc(func(b []byte) (int, error) {
		if len(b) > 0 {
			p.mu.Lock()
			if p.first == 0 {
				p.first = time.Since(p.start)
			}
			p.mu.Unlock()
		}
		return w.Write(b)
	})
}

// String summarizes the milestones reached, in ms since ssh started: "connected 120, authenticated 460, command 470, output 900".
func (p *sshPhases) String() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	var parts []string
	for _, m := range []struct {
		name string
		at   time.Duration
	}{{"connected", p.connected}, {"authenticated", p.authed}, {"command", p.sent}, {"output", p.first}} {
		if m.at > 0 {
			parts = append(parts, fmt.Sprintf("%s %d", m.name, m.at.Milliseconds()))
		}
	}
	return strings.Join(parts, ", ")
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(b []byte) (int, error) { return f(b) }
