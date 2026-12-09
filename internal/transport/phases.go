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
	line                           []byte
	connected, authed, sent, first time.Duration
}

func newPhases(next io.Writer) *sshPhases { return &sshPhases{start: time.Now(), next: next} }

// verboseOnly are the prefixes of the lines ssh writes only because of -v.
var verboseOnly = []string{"debug1:", "OpenSSH_", "Authenticated to ", "Transferred: ", "Bytes per second: "}

func (p *sshPhases) Write(b []byte) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	n := len(b)
	for len(b) > 0 {
		line, rest, complete := bytes.Cut(b, []byte{'\n'})
		p.line = append(p.line, line...)
		if !complete {
			break
		}
		p.take(string(p.line) + "\n")
		p.line = p.line[:0]
		b = rest
	}
	return n, nil
}

// take handles one whole line (the lock is held).
func (p *sshPhases) take(line string) {
	at := time.Since(p.start)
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
	}
	for _, v := range verboseOnly {
		if strings.HasPrefix(line, v) {
			return
		}
	}
	_, _ = io.WriteString(p.next, line)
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
