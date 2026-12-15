// Package agentexec lets the hub run commands on an edge while the edge's owner keeps an agent session open (decision D43).
//
//	gitsi agent run -> 127.0.0.1 (hub) -> gitsi serve --stdio -> the SSH session the edge opened -> Runner (edge) -> process
//
// The hub's side of the session (Serve) is a switchboard: it publishes a loopback endpoint in a private file and joins each
// authenticated connection to a stream of the session, without reading it. The edge's side (Runner) decides and runs. Each command
// is a new process, and nothing it starts outlives it, its caller or the session.
package agentexec

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/ShizukaJiku/gitsi/internal/shellcmd"
)

const (
	// Capability identifies the agent sessions that run commands in the SSH handshake.
	Capability = "agent-exec-v1"
	// MaxRunning is how many commands a session runs at once.
	MaxRunning = 8
	// maxRequest fits any command line Windows accepts, with room for its encoding.
	maxRequest = 256 << 10
	// maxEvent bounds one line of the answer: a chunk of output after decoding and JSON escaping.
	maxEvent = 2 << 20
)

// Request is a command to run on the edge: a program with its arguments, or a script for a shell.
type Request struct {
	Argv      []string `json:"argv,omitempty"`
	Shell     string   `json:"shell,omitempty"`
	Script    string   `json:"script,omitempty"`
	Cwd       string   `json:"cwd,omitempty"`        // relative to the folder the session was opened in
	TimeoutMS int64    `json:"timeout_ms,omitempty"` // 0: no limit
}

// Validate checks the request's shape; whether it can run is only known on the edge.
func (r Request) Validate() error {
	switch {
	case r.TimeoutMS < 0:
		return errors.New("the timeout is negative")
	case len(r.Argv) > 0 && (r.Shell != "" || r.Script != ""):
		return errors.New("give a program or a script, not both")
	case len(r.Argv) > 0 && r.Argv[0] == "":
		return errors.New("the program is empty")
	case len(r.Argv) == 0 && r.Shell == "":
		return errors.New("there is no command")
	case r.Shell != "" && !slices.Contains(shellcmd.Shells, r.Shell):
		return fmt.Errorf("unknown shell %q: use %s", r.Shell, strings.Join(shellcmd.Shells, ", "))
	case r.Shell != "" && strings.TrimSpace(r.Script) == "":
		return errors.New("the script is empty")
	}
	return nil
}

// String shows the command as the edge's owner reads it: whole, and with the shell that runs it.
func (r Request) String() string {
	if r.Shell != "" {
		return "[" + r.Shell + "] " + visible(r.Script)
	}
	parts := make([]string, len(r.Argv))
	for i, arg := range r.Argv {
		if parts[i] = visible(arg); arg == "" || strings.ContainsAny(arg, " \t\n\"'") {
			parts[i] = `"` + parts[i] + `"`
		}
	}
	return strings.Join(parts, " ")
}

// visible is Printable with a mark where something was left out: what is approved and recorded is what runs.
func visible(s string) string {
	return clean(strings.ReplaceAll(s, "\r\n", "\n"), '\uFFFD')
}

// Printable makes a text of the other machine fit for the terminal: no control sequences and nothing that reorders or hides what is
// shown. Line ends and tabs stay.
func Printable(s string) string { return clean(strings.ReplaceAll(s, "\r", "\n"), -1) }

func clean(s string, instead rune) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || r == '\t':
			return r
		case unicode.IsControl(r) || unicode.Is(unicode.Cf, r):
			return instead
		}
		return r
	}, s)
}

// Event types.
const (
	EventWaiting = "waiting" // the edge's owner is being asked
	EventOut     = "out"     // Data is standard output
	EventErr     = "err"     // Data is standard error
	EventDone    = "done"    // the last one: how it ended
)

// Failures: why a command did not end on its own.
const (
	FailTimeout     = "timeout"     // it ran past its limit and was stopped
	FailDenied      = "denied"      // the edge did not allow it; nothing ran
	FailNotStarted  = "not-started" // the program or the folder does not exist; nothing ran
	FailBusy        = "busy"        // too many commands at once; nothing ran
	FailUnreachable = "unreachable" // no session took it; nothing ran
	FailLost        = "lost"        // the session ended midway: it may have run
)

// Event is one line of the answer to a Request.
type Event struct {
	Type string `json:"t"`
	Data string `json:"d,omitempty"`
	// With EventDone. Exit only counts when Failure is empty; Message explains a Failure.
	Exit       int    `json:"exit,omitempty"`
	Failure    string `json:"error,omitempty"`
	Message    string `json:"message,omitempty"`
	DurationMS int64  `json:"duration_ms,omitempty"`
}

// Session describes an edge with an agent session open.
type Session struct {
	Edge    string    `json:"edge"` // user@machine
	OS      string    `json:"os"`
	Arch    string    `json:"arch"`
	Cwd     string    `json:"cwd"`
	Version string    `json:"version"`
	Since   time.Time `json:"since"`
}
