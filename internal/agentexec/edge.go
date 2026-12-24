package agentexec

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/gateway"
	"github.com/ShizukaJiku/gitsi/internal/localauth"
	"github.com/ShizukaJiku/gitsi/internal/procx"
	"github.com/ShizukaJiku/gitsi/internal/shellcmd"
	"github.com/ShizukaJiku/gitsi/internal/winps"
)

// maxAudited is how much of a command line the audit log keeps.
const maxAudited = 500

// auditedLine is the command as recorded: a longer one is cut, with the length and the hash of the whole of it.
func auditedLine(line string) string {
	runes := []rune(line)
	if len(runes) <= maxAudited {
		return line
	}
	return fmt.Sprintf("%s... (%d bytes, sha256=%x)", string(runes[:maxAudited]), len(line), sha256.Sum256([]byte(line)))
}

// Runner is the edge's side: it runs what the hub asks for. One Runner outlives the sessions of `agent open` (a reconnection), so the
// numbers it gives the commands do not repeat.
type Runner struct {
	Dir     string                                                       // the folder commands start in
	Allowed func() error                                                 // asked before each command: the policy may have changed
	Approve func(ctx context.Context, n int, r Request, cwd string) bool // nil: the open session is the consent
	Show    func(n int, e Event)                                         // what happens, for the terminal; EventStart carries the command
	Audit   func(action, detail string)

	mu      sync.Mutex
	last    int
	running int
	leaving bool
	idle    time.Time
}

// EventStart is only for Runner.Show: Data is the command.
const EventStart = "start"

// waitDelay is how long a command that ended may keep its output open through a process it left behind (a variable for tests).
var waitDelay = 10 * time.Second

// Idle is how long nothing has been running: 0 while a command runs.
func (r *Runner) Idle() time.Duration {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.running > 0 || r.idle.IsZero() {
		r.idle = time.Now()
	}
	return time.Since(r.idle)
}

// Serve runs the hub's requests until the session ends, and returns once every command has stopped.
func (r *Runner) Serve(ctx context.Context, link *gateway.Link) error {
	return link.Serve(ctx, func(ctx context.Context, _ string, accept func() (io.ReadWriteCloser, error)) error {
		conn, err := accept()
		if err != nil {
			return err
		}
		r.handle(ctx, conn)
		return nil
	})
}

// handle serves one request: the first line of conn. Anything else that arrives is ignored, and its end means the caller left.
func (r *Runner) handle(session context.Context, conn io.ReadWriteCloser) {
	ctx, cancel := context.WithCancel(session)
	defer cancel()
	defer context.AfterFunc(ctx, func() { conn.Close() })() // a write never waits for a caller or a session that is gone

	answer := &events{enc: json.NewEncoder(conn)}
	rd := bufio.NewReader(conn)
	var req Request
	if err := localauth.ReadLine(rd, &req, maxRequest); err != nil {
		return
	}
	go func() { _, _ = io.Copy(io.Discard, rd); cancel() }()

	n, busy := r.begin()
	if busy != "" {
		answer.done(conn, Event{Failure: FailBusy, Message: busy})
		return
	}
	defer r.end()
	show := func(e Event) {
		if r.Show != nil {
			r.Show(n, e)
		}
	}
	end := r.run(ctx, n, req, func(e Event) { show(e); answer.send(e) })
	end.Type = EventDone
	show(end)
	answer.done(conn, end)
	select { // the caller leaves when it has the end: until then the session is in use
	case <-ctx.Done():
	case <-time.After(waitDelay):
	}
}

// Leave says whether nothing is running, and then refuses what comes next: the session can end without cutting a command. Whoever asks
// gives an instant to a refusal on its way. With refuse nothing else starts from now on, while what runs ends.
func (r *Runner) Leave(refuse bool) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.leaving = r.leaving || refuse || r.running == 0
	return r.running == 0
}

// begin gives a command its number, or says why it cannot start.
func (r *Runner) begin() (n int, busy string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	switch {
	case r.leaving:
		return 0, "the session on the edge is closing or changing to a new version of gitsi: run it again in a few seconds"
	case r.running >= MaxRunning:
		return 0, fmt.Sprintf("%d commands are already running on the edge", MaxRunning)
	}
	r.running++
	r.last++
	return r.last, ""
}

func (r *Runner) end() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.running--
	r.idle = time.Now()
}

func (r *Runner) audit(action string, n int, detail string) {
	if r.Audit != nil {
		r.Audit(action, fmt.Sprintf("#%d %s", n, detail))
	}
}

// run takes a request to its end and says how it ended. ctx ends with the caller or the session.
func (r *Runner) run(ctx context.Context, n int, req Request, emit func(Event)) Event {
	line := req.String()
	if req.Cwd != "" {
		line = "(in " + Printable(req.Cwd) + ") " + line
	}
	if r.Show != nil {
		r.Show(n, Event{Type: EventStart, Data: line})
	}
	audited := auditedLine(line)
	denied := func(message string) Event {
		r.audit("agent.denied", n, audited)
		return Event{Failure: FailDenied, Message: message}
	}
	if err := req.Validate(); err != nil {
		return Event{Failure: FailNotStarted, Message: err.Error()}
	}
	if err := r.Allowed(); err != nil {
		return denied(err.Error())
	}
	cwd := req.Cwd
	if !filepath.IsAbs(cwd) {
		cwd = filepath.Join(r.Dir, cwd)
	}
	if st, err := os.Stat(cwd); err != nil || !st.IsDir() {
		return Event{Failure: FailNotStarted, Message: "there is no folder " + cwd + " on the edge"}
	}
	if r.Approve != nil {
		emit(Event{Type: EventWaiting})
		if ok := r.Approve(ctx, n, req, cwd); ctx.Err() != nil {
			return Event{Failure: FailLost, Message: "it did not run: the session or the caller ended"}
		} else if !ok {
			return denied("the edge's owner did not allow it")
		}
		if err := r.Allowed(); err != nil { // the answer may take long
			return denied(err.Error())
		}
		r.mu.Lock()
		leaving := r.leaving
		r.mu.Unlock()
		if leaving {
			return denied("the session on the edge is closing")
		}
	}

	cmd, err := command(req)
	if err != nil {
		return Event{Failure: FailNotStarted, Message: err.Error()}
	}
	stdout := shellcmd.NewDecoder(writer(func(s string) { emit(Event{Type: EventOut, Data: s}) }))
	stderr := shellcmd.NewDecoder(writer(func(s string) { emit(Event{Type: EventErr, Data: s}) }))
	// Stdin stays empty: what asks for data fails instead of hanging. git would still ask on the console nobody sees, and Git
	// Credential Manager would open a window on the edge's desktop (it ignores GIT_TERMINAL_PROMPT): an expired credential
	// must fail at once with git's message, not wait for the timeout while the owner finds a sign-in dialog.
	cmd.Dir, cmd.Stdout, cmd.Stderr, cmd.WaitDelay = cwd, stdout, stderr, waitDelay
	if cmd.Env == nil {
		cmd.Env = winps.Env(os.Environ())
	}
	cmd.Env = append(cmd.Env, "GIT_TERMINAL_PROMPT=0", "GCM_INTERACTIVE=never")

	start := time.Now()
	stop, err := procx.StartTree(procx.Background(cmd))
	if err != nil {
		return Event{Failure: FailNotStarted, Message: err.Error()}
	}
	defer stop()                                               // also what the command left running
	r.audit("agent.run", n, "in "+Printable(cwd)+": "+audited) // before it ends: a machine that goes off keeps the record
	defer context.AfterFunc(ctx, stop)()
	var timedOut atomic.Bool
	limit := time.Duration(req.TimeoutMS) * time.Millisecond
	if limit > 0 {
		defer time.AfterFunc(limit, func() { timedOut.Store(true); stop() }).Stop()
	}

	err = cmd.Wait()
	_, _ = stdout.Close(), stderr.Close()
	took := time.Since(start)
	end := Event{Exit: cmd.ProcessState.ExitCode(), DurationMS: took.Milliseconds()}
	how := fmt.Sprintf("exit %d", end.Exit)
	switch {
	case ctx.Err() != nil:
		end.Failure, end.Message = FailLost, "it was stopped: the session or the caller ended"
		how = "stopped: the session or the caller ended"
	case timedOut.Load():
		end.Failure, end.Message = FailTimeout, fmt.Sprintf("it did not end in %s and was stopped", limit)
		how = "stopped: timeout"
	case end.Exit < 0: // a signal nobody here sent
		end.Exit, how = 255, fmt.Sprint(err)
	}
	r.audit("agent.end", n, fmt.Sprintf("%s in %s", how, took.Round(time.Millisecond)))
	return end
}

// command builds the process of a validated request.
func command(req Request) (*exec.Cmd, error) {
	if req.Shell != "" {
		return shellcmd.Command(req.Shell, req.Script)
	}
	cmd := exec.Command(req.Argv[0], req.Argv[1:]...)
	return cmd, cmd.Err
}

// events writes the answer's lines, from the goroutines of both outputs.
type events struct {
	mu  sync.Mutex
	enc *json.Encoder
}

func (a *events) send(e Event) {
	a.mu.Lock()
	defer a.mu.Unlock()
	_ = a.enc.Encode(e) // a caller that left ends the command through its context
}

func (a *events) done(conn io.Closer, e Event) {
	e.Type = EventDone
	a.send(e)
	if half, ok := conn.(interface{ CloseWrite() error }); ok {
		_ = half.CloseWrite()
	}
}

type writer func(string)

func (w writer) Write(p []byte) (int, error) { w(string(p)); return len(p), nil }
