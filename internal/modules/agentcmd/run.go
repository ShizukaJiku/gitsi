package agentcmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/agentexec"
	"github.com/ShizukaJiku/gitsi/internal/fault"
	"github.com/ShizukaJiku/gitsi/internal/machines"
	"github.com/ShizukaJiku/gitsi/internal/module"
	"github.com/ShizukaJiku/gitsi/internal/policy"
	"github.com/ShizukaJiku/gitsi/internal/shellcmd"
)

const runUsage = "usage: gitsi agent run [-edge <machine>] [-cwd <folder>] [-timeout 10m] -- <program> [args...]\n" +
	"       gitsi agent run -shell <powershell|cmd|bash|sh> \"<script>\"   (- reads the script from the input)"

// maxScript bounds a script read from the input; agentexec has the exact limit.
const maxScript = 1 << 20

func runCmd(ctx context.Context, env *module.Env, args []string) error {
	fs := module.NewFlagSet("agent run", env.Stderr)
	edge := fs.String("edge", "", "which edge (alias or user@machine), when several have a session open")
	cwd := fs.String("cwd", "", "folder on the edge, absolute or relative to the one 'agent open' was started in")
	timeout := fs.Duration("timeout", 10*time.Minute, "stop the command after this long; 0 = no limit")
	shell := fs.String("shell", "", "run a script in this shell: "+strings.Join(shellcmd.Shells, ", "))
	// the options go before the command; everything else is the command as it is
	if err := fs.Parse(args); err != nil {
		return err
	}
	rest := fs.Args()
	req := agentexec.Request{Cwd: *cwd, TimeoutMS: timeout.Milliseconds()}
	switch {
	case len(rest) == 0:
		return errors.New(runUsage)
	case *shell == "":
		req.Argv = rest
	case len(rest) > 1:
		return errors.New("with -shell the script is a single argument: put it in quotes, or use - to read it from the input")
	default:
		req.Shell, req.Script = *shell, rest[0]
		if req.Script == "-" {
			data, err := io.ReadAll(io.LimitReader(env.Stdin, maxScript))
			if err != nil {
				return fmt.Errorf("reading the script: %w", err)
			}
			req.Script = string(data)
		}
	}
	if err := req.Validate(); err != nil {
		return err
	}
	dir, err := agentexec.DefaultDir()
	if err != nil {
		return err
	}

	var stdout, stderr io.Writer = env.Stdout, env.Stderr
	out, errOut := &capped{}, &capped{}
	if env.JSON {
		stdout, stderr = out, errOut
	}
	name, end, err := runOnEdge(ctx, dir, machines.Of(env.Config).Name(*edge), req, func(e agentexec.Event) {
		switch e.Type {
		case agentexec.EventOut:
			_, _ = io.WriteString(stdout, e.Data)
		case agentexec.EventErr:
			_, _ = io.WriteString(stderr, e.Data)
		case agentexec.EventWaiting:
			fmt.Fprintln(env.Stderr, "waiting for approval on the edge")
		}
	})
	var several *agentexec.SeveralError
	if errors.As(err, &several) {
		fmt.Fprintln(env.Stderr, "agent run:", several)
		return &module.ExitError{Code: 2}
	}
	if err != nil {
		return err
	}
	_ = policy.Audit(env.Config.Policy, "agent.run", fmt.Sprintf("edge=%s program=%s failure=%s", name, program(req), end.Failure))
	failure := failed(ctx, name, end)
	if env.JSON {
		if err := env.PrintJSON(result{Edge: name, Exit: end.Exit, Error: end.Failure, Message: end.Message,
			Stdout: out.String(), Stderr: errOut.String(), Truncated: out.cut || errOut.cut, DurationMS: end.DurationMS}); err != nil {
			return err
		}
		if fe, ok := fault.As(failure); ok {
			return &module.ExitError{Code: fe.Kind.ExitCode()}
		} else if failure != nil {
			return &module.ExitError{Code: 1}
		}
	}
	if failure != nil {
		return failure
	}
	if end.Exit != 0 {
		return &module.ExitError{Code: end.Exit}
	}
	return nil
}

// program is what the hub's record keeps of a command, like `run`: its arguments are on the edge's.
func program(req agentexec.Request) string {
	if req.Shell != "" {
		return req.Shell
	}
	return req.Argv[0]
}

// failed is the error of a command that did not end on its own; nil when it did.
func failed(ctx context.Context, edge string, end agentexec.Event) error {
	switch end.Failure {
	case "":
		return nil
	case agentexec.FailTimeout:
		return fault.New(fault.Timeout, end.Message, "give it longer with -timeout")
	case agentexec.FailLost:
		if ctx.Err() != nil {
			return errors.New("interrupted: the edge stops the command")
		}
		return fault.New(fault.Unreachable, end.Message, "see on "+edge+" what it did before running it again")
	}
	return fmt.Errorf("%s: %s", end.Failure, end.Message)
}

// result is what --json prints. Error is empty when the command ended on its own, whatever its exit code.
type result struct {
	Edge       string `json:"edge"`
	Exit       int    `json:"exit"`
	Error      string `json:"error"`
	Message    string `json:"message,omitempty"`
	Stdout     string `json:"stdout"`
	Stderr     string `json:"stderr"`
	Truncated  bool   `json:"truncated"`
	DurationMS int64  `json:"duration_ms"`
}

// runOnEdge is a var for tests.
var runOnEdge = agentexec.Run

// maxCaptured is how much of each output --json keeps: its beginning.
const maxCaptured = 4 << 20

type capped struct {
	strings.Builder
	cut bool
}

func (c *capped) Write(p []byte) (int, error) { return c.WriteString(string(p)) }

// WriteString keeps what fits, without cutting a character.
func (c *capped) WriteString(s string) (int, error) {
	if c.cut || c.Len()+len(s) > maxCaptured {
		keep := ""
		if !c.cut {
			keep = strings.ToValidUTF8(s[:maxCaptured-c.Len()], "")
		}
		c.cut = true
		c.Builder.WriteString(keep)
		return len(s), nil
	}
	return c.Builder.WriteString(s)
}
