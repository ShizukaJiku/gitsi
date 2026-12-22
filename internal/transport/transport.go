// Package transport defines how gitsi talks to the hub.
//
// Invariant (the edge exposes nothing): this interface does NOT offer reverse forwarding (-R) nor listening outside loopback.
// What is forbidden cannot be asked for: the API does not exist.
package transport

import (
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/ShizukaJiku/gitsi/internal/fault"
)

// Result is the output of a remote command.
type Result struct {
	Stdout   string
	Stderr   string
	ExitCode int
}

// Stream is a bidirectional channel with a remote process (stdin/stdout), used by the hub protocol.
type Stream interface {
	io.ReadWriteCloser
}

// Forward is a local tunnel: 127.0.0.1:LocalPort (edge) -> RemoteHost:RemotePort (as seen from the hub). The local side is always
// 127.0.0.1; an empty RemoteHost means the hub's 127.0.0.1.
type Forward struct {
	LocalPort  int
	RemoteHost string
	RemotePort int
}

// Tunnel is a running tunnel process.
type Tunnel interface {
	// Wait blocks until the tunnel ends.
	Wait() error
	// Close stops it.
	Close() error
}

// Transport is the edge's only way to the hub.
type Transport interface {
	// Run runs a command on the hub (remote shell: PowerShell) and returns its output.
	Run(ctx context.Context, command string) (Result, error)
	// Stream runs a command on the hub and exposes its stdin/stdout (for `gitsi serve --stdio`).
	Stream(ctx context.Context, command string) (Stream, error)
	// Forward opens local tunnels (-L), always bound to 127.0.0.1.
	Forward(ctx context.Context, forwards []Forward) (Tunnel, error)
}

// Executor runs a command on the hub with live output (for `run`). It is optional, like Fetcher: the commands that need it ask
// for it with a type assertion and the rest never notice.
type Executor interface {
	// Exec returns the remote command's exit code; err only when ssh could not run.
	Exec(ctx context.Context, command string, stdout, stderr io.Writer) (int, error)
}

// Caller is optional: a Transport that runs a command with an input and its output live (gitsi __hub, docs/HUB-OPS.md).
type Caller interface {
	// Call returns the remote command's exit code; err only when ssh could not run.
	Call(ctx context.Context, command string, stdin io.Reader, stdout, stderr io.Writer) (int, error)
}

// Sheller is optional: a Transport that opens the hub's own shell on the user's terminal (gitsi connect).
type Sheller interface {
	// Shell returns the exit code the shell ended with; err only when ssh could not run. in and out must be the terminal itself.
	Shell(ctx context.Context, in io.Reader, out, errw io.Writer) (int, error)
}

// OSOf is the hub's system as the transport knows it (config hub.os, which setup edge learns from the hub's greeting): "" when it
// is not known, as in every configuration made before 2.0, whose hubs all run Windows.
func OSOf(t any) string {
	if o, ok := t.(interface{ RemoteOS() string }); ok {
		return o.RemoteOS()
	}
	return ""
}

// Router is optional: a Transport that finds its way to the hub, directly or through the tunnel (SSHExec).
type Router interface {
	// Tunneling says whether the connections go through the tunnel.
	Tunneling() bool
	// Recheck, while tunneling, moves the next connections to the hub's address once it answers, and reports that change.
	Recheck(ctx context.Context) bool
}

// Tunneling says whether t is a Router that goes through the tunnel now.
func Tunneling(t any) bool {
	r, ok := t.(Router)
	return ok && r.Tunneling()
}

// LoginProbe is the command that tries a login to the hub: it changes nothing there, and LoggedIn recognizes its answer.
const LoginProbe = "echo gitsi-ok"

// LoggedIn says whether res is the answer of LoginProbe, so the hub's shell ran it.
func LoggedIn(res Result) bool { return strings.Contains(res.Stdout, "gitsi-ok") }

// Login tries a login to the hub through t with LoginProbe. A failure ssh explains stays the transport's error (a *fault.Error);
// a shell that answered something else gives its exit code and output.
func Login(ctx context.Context, t Transport) error {
	res, err := t.Run(ctx, LoginProbe)
	if err != nil {
		return err
	}
	if !LoggedIn(res) {
		return fmt.Errorf("unexpected answer from the hub to a login (exit code %d): %s", res.ExitCode, strings.TrimSpace(res.Stdout+" "+res.Stderr))
	}
	return nil
}

// IsWindows says whether hubOS (from OSOf) is Windows: unknown counts as Windows.
func IsWindows(hubOS string) bool { return hubOS == "" || hubOS == "windows" }

// Invoke is the hub shell's command line that runs program with args: PowerShell on Windows (where the call operator & is
// needed), sh elsewhere. program must pass safe.Path (it has no quote), so single quotes hold it in both shells.
func Invoke(hubOS, program, args string) string {
	if IsWindows(hubOS) {
		return "& '" + program + "' " + args
	}
	return "'" + program + "' " + args
}

// StreamDiagnostics is optional: a Stream that can explain why it does not answer (stderr of the process or of ssh).
type StreamDiagnostics interface {
	Stderr() string
	Fault() *fault.Error
}

// TunnelOpener is optional: a Tunnel that knows when its ports work.
type TunnelOpener interface {
	// Opened is closed once the hub accepted this machine and the local ports are listening.
	Opened() <-chan struct{}
}

// TunnelDiagnostics is optional: a Tunnel that can explain why it ended.
type TunnelDiagnostics interface {
	Fault() *fault.Error
}
