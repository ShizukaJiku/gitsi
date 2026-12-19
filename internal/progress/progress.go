// Package progress shows the user the progress of slow work: named phases (packing, hashing, verifying...) and transfers with
// percentage, speed and remaining time. It writes only to the diagnostics output (stderr), never to stdout.
//
// On a real console it redraws a single line; on a pipe or a log it writes separate, spaced-out lines so as not to flood it. With
// Quiet it writes nothing. It has no dependencies: console detection uses only the standard library.
package progress

import (
	"fmt"
	"io"
	"math"
	"os"
	"strings"
	"sync"
	"time"
)

// Options tunes the Reporter. Zero values take the default.
type Options struct {
	Out   io.Writer // where to write (stderr); nil = write nothing
	Quiet bool      // write nothing
	TTY   bool      // Out is a console: redraw one line instead of appending lines

	Now        func() time.Time // clock (for tests)
	MinSize    int64            // a smaller transfer shows nothing (default 1 MiB)
	PhaseDelay time.Duration    // a phase is announced only if it lasts longer than this (default 1 s)
	TTYEvery   time.Duration    // on a console, how often to redraw (default 400 ms)
	LineEvery  time.Duration    // without a console, longest gap between lines even if the percentage does not change (default 10 s)
}

// Reporter is safe for concurrent use.
type Reporter struct {
	opt  Options
	mu   sync.Mutex
	live bool // a console line is half-written (no newline yet)
	last int  // width of that line, to erase the leftover when redrawing
}

// New creates a Reporter.
func New(o Options) *Reporter {
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.MinSize <= 0 {
		o.MinSize = 1 << 20
	}
	if o.PhaseDelay <= 0 {
		o.PhaseDelay = time.Second
	}
	if o.TTYEvery <= 0 {
		o.TTYEvery = 400 * time.Millisecond
	}
	if o.LineEvery <= 0 {
		o.LineEvery = 10 * time.Second
	}
	if o.Out == nil {
		o.Quiet = true
	}
	return &Reporter{opt: o}
}

// IsTerminal reports whether w is a console (and not a file or a pipe).
func IsTerminal(w io.Writer) bool {
	f, ok := w.(*os.File)
	if !ok {
		return false
	}
	st, err := f.Stat()
	return err == nil && st.Mode()&os.ModeCharDevice != 0
}

// endLive ends the current console line (if any) so what follows starts on a new line. Called with r.mu held.
func (r *Reporter) endLive() {
	if r.live {
		fmt.Fprintln(r.opt.Out)
		r.live, r.last = false, 0
	}
}

// Phase announces a phase ("Packing folder") only if it lasts longer than PhaseDelay: fast work does not clutter the output. Call
// the returned function when the phase ends (defer works too).
func (r *Reporter) Phase(msg string) (end func()) {
	if r == nil || r.opt.Quiet {
		return func() {}
	}
	var (
		mu   sync.Mutex
		done bool
	)
	t := time.AfterFunc(r.opt.PhaseDelay, func() {
		mu.Lock()
		defer mu.Unlock()
		if done {
			return
		}
		r.mu.Lock()
		defer r.mu.Unlock()
		r.endLive()
		fmt.Fprintf(r.opt.Out, "  %s...\n", msg)
	})
	return func() {
		mu.Lock()
		done = true
		mu.Unlock()
		t.Stop()
	}
}

// Track shows the current activity and repeats it with elapsed time while it is still running. Every line starts with the time of day.
// Call stop when the operation ends. Updates and heartbeats share the reporter's output lock.
func (r *Reporter) Track(initial string) (update func(string), stop func()) {
	if r == nil || r.opt.Quiet {
		return func(string) {}, func() {}
	}
	var mu sync.Mutex
	label := initial
	started := r.opt.Now()
	last := started
	write := func(message string) {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.endLive()
		fmt.Fprintln(r.opt.Out, r.clock()+"  "+message)
	}
	write(label)
	done := make(chan struct{})
	finished := make(chan struct{})
	ticker := time.NewTicker(r.opt.LineEvery)
	go func() {
		defer close(finished)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case <-ticker.C:
				mu.Lock()
				now := r.opt.Now()
				if now.Sub(last) >= r.opt.LineEvery {
					write(fmt.Sprintf("%s (%s elapsed)", label, Duration(now.Sub(started))))
					last = now
				}
				mu.Unlock()
			}
		}
	}()
	return func(next string) {
			mu.Lock()
			defer mu.Unlock()
			if next != label {
				label = next
				started = r.opt.Now()
				last = started
				write(label)
			}
		}, sync.OnceFunc(func() {
			close(done)
			<-finished
		})
}

// Transfer returns the function to pass as the progress callback (done, total) of a transfer of total bytes, or nil when there
// is nothing to show (Quiet or a small transfer). after, when not empty, is appended to the final line: what follows the
// transfer ("verifying on the hub").
func (r *Reporter) Transfer(label string, total int64, after string) func(done, total int64) {
	if r == nil || r.opt.Quiet || total < r.opt.MinSize {
		return nil
	}
	var (
		started, finished bool
		start, lastPrint  time.Time
		base              int64 // what was already done when it started (a resumed upload)
		lastDecile        = -1
	)
	return func(done, tot int64) {
		r.mu.Lock()
		defer r.mu.Unlock()
		if finished {
			return
		}
		if tot <= 0 {
			tot = total
		}
		if done > tot {
			done = tot
		}
		now := r.opt.Now()
		if !started {
			started, start, base = true, now, done
		}
		elapsed := now.Sub(start)
		rate := rateOf(done-base, elapsed)

		if done >= tot {
			finished = true
			line := fmt.Sprintf("  %s: 100%% (%s in %s", label, Bytes(tot), Duration(elapsed))
			if avg := rateOf(tot-base, elapsed); avg > 0 {
				line += ", " + Bytes(int64(avg)) + "/s"
			}
			line += ")"
			if after != "" {
				line += " - " + after + "..."
			}
			r.write(line, true)
			return
		}

		pct := int(done * 100 / tot)
		line := fmt.Sprintf("  %s: %d%% (%s / %s)", label, pct, Bytes(done), Bytes(tot))
		if rate > 0 {
			line += fmt.Sprintf(" %s/s", Bytes(int64(rate)))
			if eta := time.Duration(float64(tot-done) / rate * float64(time.Second)); eta > 0 {
				line += ", ~" + Duration(eta) + " left"
			}
		}
		if r.opt.TTY {
			if !lastPrint.IsZero() && now.Sub(lastPrint) < r.opt.TTYEvery {
				return
			}
			lastPrint = now
			r.write(line, false)
			return
		}
		// without a console: one line per ten percent, or a heartbeat when the link is so slow that it takes long
		if pct/10 == lastDecile && !lastPrint.IsZero() && now.Sub(lastPrint) < r.opt.LineEvery {
			return
		}
		lastDecile, lastPrint = pct/10, now
		r.write(line, true)
	}
}

// Steps renders Compose-style phase rows: one row per phase (Build, Infra, Services...), each ending with a state word and the
// time it took. On a console the active row is rewritten in place with a live timer; on a pipe or log one line is written when
// the row closes, and one every stepsHeartbeat meanwhile. Every line that stays starts with the time of day. It is silent with
// Quiet. Safe for concurrent use.
type Steps struct {
	r       *Reporter
	mu      sync.Mutex
	open    bool
	label   string
	state   string
	detail  string
	failed  bool
	start   time.Time
	done    chan struct{} // closed to stop the live timer (TTY only)
	stopped chan struct{}
}

// stepsHeartbeat is how often the row in progress is written without a console, so that a slow phase is not mistaken for a hung one.
// A variable for tests.
var stepsHeartbeat = 30 * time.Second

// clock is the time of day that starts every line that stays: a pause between two of them can then be seen.
func (r *Reporter) clock() string { return r.opt.Now().Format("15:04:05") }

// Steps starts a phase-row reporter on this reporter's output. Close it when the work ends.
func (r *Reporter) Steps() *Steps {
	s := &Steps{r: r}
	if r == nil || r.opt.Quiet {
		return s
	}
	every := time.Second
	if !r.opt.TTY {
		every = stepsHeartbeat
	}
	s.done, s.stopped = make(chan struct{}), make(chan struct{})
	done := s.done
	go func() {
		defer close(s.stopped)
		t := time.NewTicker(every)
		defer t.Stop()
		for {
			select {
			case <-done:
				return
			case <-t.C:
				s.mu.Lock()
				if s.open && !r.opt.TTY {
					r.mu.Lock()
					r.write(s.r.clock()+s.row(s.detail, false), true)
					r.mu.Unlock()
				}
				s.redraw()
				s.mu.Unlock()
			}
		}
	}()
	return s
}

// Begin opens a phase row with the given label and the state word to stamp when it ends ("healthy", "built"...). A Begin with the
// label already open is a continuation: the same row keeps running, so several internal stages collapse into one visible phase.
func (s *Steps) Begin(label, state string) {
	if s.r == nil || s.r.opt.Quiet {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.open && s.label == label {
		return
	}
	s.flush()
	s.open, s.label, s.state, s.detail, s.failed, s.start = true, label, state, "", false, s.r.opt.Now()
	s.redraw()
}

// Detail updates the active row's middle column with the current action. With no row open (messages before the first phase, or
// during rollback) it falls back to a plain line, like Track.
func (s *Steps) Detail(text string) {
	if s.r == nil || s.r.opt.Quiet {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.open {
		s.r.mu.Lock()
		s.r.endLive()
		fmt.Fprintln(s.r.opt.Out, s.r.clock()+"  "+text)
		s.r.mu.Unlock()
		return
	}
	s.detail = text
	s.redraw()
}

// Note emits a durable detail without ending the current phase.
func (s *Steps) Note(message string) {
	if s.r == nil || s.r.opt.Quiet {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.r.mu.Lock()
	s.r.endLive()
	s.r.write(s.r.clock()+"  "+message, true)
	s.r.mu.Unlock()
	s.redraw()
}

// Fail marks the active row as failed: it is stamped "failed" instead of its state word.
func (s *Steps) Fail() {
	if s.r == nil || s.r.opt.Quiet {
		return
	}
	s.mu.Lock()
	s.failed = true
	s.mu.Unlock()
}

// Close stamps the active row and stops the live timer. Safe to call again (an explicit Close plus a deferred one).
func (s *Steps) Close() {
	if s.r == nil || s.r.opt.Quiet {
		return
	}
	s.mu.Lock()
	s.flush()
	done := s.done
	s.done = nil
	s.mu.Unlock()
	if done != nil {
		close(done)
		<-s.stopped
	}
}

// redraw rewrites the running row on a console; on a pipe it does nothing (only flush prints there). Called with s.mu held.
func (s *Steps) redraw() {
	if !s.open || !s.r.opt.TTY {
		return
	}
	s.r.mu.Lock()
	s.r.write(s.row(s.detail, false), false)
	s.r.mu.Unlock()
}

// flush stamps the active row with its final state and elapsed time, then closes it. Called with s.mu held.
func (s *Steps) flush() {
	if !s.open {
		return
	}
	state := s.state
	if s.failed {
		state = "failed"
	}
	s.r.mu.Lock()
	s.r.write(s.r.clock()+s.row(state, true), true)
	s.r.mu.Unlock()
	s.open = false
}

// row formats one phase line: label, a middle column (live detail, or the final state), and elapsed time.
func (s *Steps) row(middle string, final bool) string {
	if !final && len([]rune(middle)) > 52 {
		middle = string([]rune(middle)[:49]) + "..." // ASCII only: PowerShell 5.1 mangles UTF-8
	}
	return fmt.Sprintf(" %-9s %-52s %s", s.label, middle, Duration(s.r.opt.Now().Sub(s.start)))
}

// write writes a line. On a console it leaves it open and replaces it on the next call; final closes it. Called with r.mu held.
func (r *Reporter) write(line string, final bool) {
	if !r.opt.TTY {
		fmt.Fprintln(r.opt.Out, line)
		return
	}
	pad := ""
	if n := r.last - len([]rune(line)); n > 0 {
		pad = strings.Repeat(" ", n) // the previous line was longer: erase the leftover
	}
	fmt.Fprint(r.opt.Out, "\r"+line+pad)
	r.live, r.last = true, len([]rune(line))
	if final {
		r.endLive()
	}
}

// rateOf returns bytes per second, or 0 while there is no basis for an estimate (under a second or no progress).
func rateOf(bytes int64, elapsed time.Duration) float64 {
	if bytes <= 0 || elapsed < time.Second {
		return 0
	}
	return float64(bytes) / elapsed.Seconds()
}

// Bytes gives a readable size in binary units, from B to EiB.
func Bytes(n int64) string {
	if n < 1024 {
		return fmt.Sprintf("%d B", n)
	}
	const units = "KMGTPE"
	f, u := float64(n)/1024, 0
	for math.Round(f*10) >= 10240 && u < len(units)-1 { // never "1024.0 KiB": the unit is chosen after rounding
		f, u = f/1024, u+1
	}
	return fmt.Sprintf("%.1f %ciB", f, units[u])
}

// Ago says how long ago t was, seen from now: "never" for a zero time, and "just now" for one ahead of now (another
// machine's clock).
func Ago(now, t time.Time) string {
	d := now.Sub(t)
	switch {
	case t.IsZero():
		return "never"
	case d < 0:
		return "just now"
	case d < time.Minute:
		return fmt.Sprintf("%d s ago", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%d min ago", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%d h ago", int(d.Hours()))
	}
	return fmt.Sprintf("%d days ago", int(d.Hours()/24))
}

// OnOff is how a switch is shown everywhere.
func OnOff(b bool) string {
	if b {
		return "on"
	}
	return "off"
}

// ShortCommit, ShortDigest and ShortID abbreviate what is shown of a git commit, a SHA256 and a mailbox item id, so the same
// thing reads the same in every command.
func ShortCommit(sha string) string { return head(sha, 10) }

// ShortDigest is the shown part of a SHA256.
func ShortDigest(sum string) string { return head(sum, 12) }

// ShortID is the shown part of a mailbox item id.
func ShortID(id string) string { return head(id, 8) }

func head(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

// Duration gives a short readable duration: "4 s", "2 min 5 s", "1 h 3 min".
func Duration(d time.Duration) string {
	s := int64((d + 500*time.Millisecond) / time.Second)
	switch {
	case s < 60:
		return fmt.Sprintf("%d s", s)
	case s < 3600:
		return fmt.Sprintf("%d min %d s", s/60, s%60)
	}
	return fmt.Sprintf("%d h %d min", s/3600, (s%3600)/60)
}
