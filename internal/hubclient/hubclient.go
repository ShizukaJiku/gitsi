// Package hubclient opens the edge's session with `gitsi serve --stdio` on the hub, through the Transport interface.
//
// It is the only place that knows how to start the server in the remote shell (PowerShell) and how to protect itself from it:
// the channel travels as base64 text (proto.Armor) and the process is started with `& <hub's gitsi> serve --stdio`.
//
// Verified with a real powershell.exe 5.1 (internal/e2e): the direct form passes stdin/stdout through; the alternative
// `$input | & exe ...` does NOT work (PowerShell buffers $input until EOF and the server never receives the greeting).
package hubclient

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/fault"
	"github.com/ShizukaJiku/gitsi/internal/proto"
	"github.com/ShizukaJiku/gitsi/internal/transport"
)

// HandshakeTimeout is how long each way of starting the server waits for the greeting. It outlasts ssh's own connection deadline
// (transport.ConnectTimeout) with room for PowerShell to start on the hub: with equal deadlines the greeting gives up at the very
// moment ssh would explain why (an unreachable hub), and the cause is lost.
var HandshakeTimeout = transport.ConnectTimeout + 10*time.Second

// Conn is a negotiated session with the hub.
type Conn struct {
	RW     io.ReadWriter // channel already wrapped in base64
	Hello  proto.Hello   // the hub's greeting
	Method string        // the launch form that worked ("hub-config" or "path")
	stream transport.Stream
}

// Close ends the session and the remote process.
func (c *Conn) Close() error { return c.stream.Close() }

type method struct{ name, command string }

// launchFromHubConfig starts the server on the hub WITHOUT the edge knowing any path: the command itself reads the hub's
// configuration (~/.gitsi/config.json, always in the user's home folder) to learn where gitsi lives, and falls back to the default
// folder. The hub (config.home) decides where the binary is, not the edge.
const launchFromHubConfig = `$c = $null; try { $c = Get-Content -Raw -Encoding UTF8 -LiteralPath (Join-Path $env:USERPROFILE '.gitsi\config.json') -ErrorAction Stop | ConvertFrom-Json } catch { }; ` +
	`$h = if ($c -and $c.home) { $c.home } else { Join-Path $env:USERPROFILE '.gitsi' }; & (Join-Path $h 'gitsi.exe') serve --stdio`

// launchMethods are the ways to start the server in the hub's shell, in order: PowerShell's on Windows, sh's elsewhere, both
// (Windows first) when the hub's system is not known yet. The Windows forms are verified against a real powershell.exe.
func launchMethods(hubOS string) []method {
	windows := []method{
		{"hub-config", launchFromHubConfig},
		{"path", "& gitsi serve --stdio"}, // fallback: gitsi is on the PATH of the hub's user
	}
	// shortcut: a POSIX hub's config.home is not read here (no JSON parser in sh); add it with the Linux hub (plan 2.1).
	posix := []method{
		{"posix-home", `"$HOME/.gitsi/gitsi" serve --stdio`},
		{"posix-path", "gitsi serve --stdio"},
	}
	switch {
	case hubOS == "":
		return append(windows, posix...)
	case transport.IsWindows(hubOS):
		return windows
	}
	return posix
}

// Dial opens a session with `gitsi serve --stdio` on the hub. It needs no path: the hub knows where its gitsi is.
func Dial(ctx context.Context, tr transport.Transport, caps ...string) (*Conn, error) {
	if tr == nil {
		return nil, fault.New(fault.NotConfigured, "this machine has no hub configured", "gitsi setup edge -host <hub-ip> -user <user>")
	}
	var errs []string
	for _, m := range launchMethods(transport.OSOf(tr)) {
		c, err := try(ctx, tr, m, caps)
		if err == nil {
			return c, nil
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		var re *proto.RemoteError
		fe, isFault := fault.As(err)
		if (isFault && fe.Kind != fault.HubBinary) || errors.As(err, &re) || errors.Is(err, proto.ErrVersion) {
			return nil, err // the cause is already known (network, key, server): trying another form does not help
		}
		errs = append(errs, fmt.Sprintf("%s: %v", m.name, err))
	}
	return nil, fmt.Errorf("the hub did not answer the greeting (%v). Is gitsi published on the hub? Run 'gitsi update -publish' on the hub", errs)
}

func try(ctx context.Context, tr transport.Transport, m method, caps []string) (*Conn, error) {
	st, err := tr.Stream(ctx, m.command)
	if err != nil {
		return nil, err
	}
	return negotiate(ctx, st, proto.Armor(st), m.name, caps)
}

// Over negotiates a session on a channel that already reaches a hub's serve loop with no remote shell in between (a session the
// edge's watch carries, internal/opsrelay): no launch command and no armor. method names the carrier for -v.
func Over(ctx context.Context, st transport.Stream, method string, caps ...string) (*Conn, error) {
	return negotiate(ctx, st, st, method, caps)
}

// negotiate greets the hub over rw, which runs over st, and closes st when the greeting fails.
func negotiate(ctx context.Context, st transport.Stream, rw io.ReadWriter, name string, caps []string) (*Conn, error) {
	type result struct {
		h   proto.Hello
		err error
	}
	ch := make(chan result, 1)
	go func() {
		id, verbose := proto.OpOf(ctx)
		h, err := proto.ClientHello(rw, proto.Hello{Agent: "gitsi-edge", Caps: caps, Op: id, Verbose: verbose})
		ch <- result{h, err}
	}()
	select {
	case r := <-ch:
		if r.err != nil {
			fe, tail := closeAndDiagnose(st)
			var re *proto.RemoteError
			if errors.As(r.err, &re) && re.Moved != nil { // it answered: trying again does not make it the hub
				return nil, &fault.Error{Kind: fault.NotConfigured, Err: re}
			}
			if fe != nil {
				return nil, fe
			}
			if tail != "" {
				return nil, fmt.Errorf("%w (hub error output: %s)", r.err, tail)
			}
			return nil, r.err
		}
		return &Conn{RW: rw, Hello: r.h, Method: name, stream: st}, nil
	case <-time.After(HandshakeTimeout):
		fe, tail := closeAndDiagnose(st)
		if fe != nil {
			return nil, fe
		}
		if tail != "" {
			return nil, fmt.Errorf("no answer (hub error output: %s)", tail)
		}
		return nil, errors.New("no answer")
	case <-ctx.Done():
		st.Close()
		return nil, ctx.Err()
	}
}

// Has reports whether the hub announced a capability.
func (c *Conn) Has(cap string) bool {
	for _, x := range c.Hello.Caps {
		if x == cap {
			return true
		}
	}
	return false
}

// closeAndDiagnose ends the stream and then asks it (when it can tell) for the classified cause and the end of its stderr. Closing
// first matters: the ssh process's stderr is only fully copied once it has been waited for (Close), so reading it before would
// miss the line that explains the failure ("Connection timed out", "Permission denied").
func closeAndDiagnose(st transport.Stream) (*fault.Error, string) {
	st.Close()
	d, ok := st.(transport.StreamDiagnostics)
	if !ok {
		return nil, ""
	}
	tail := strings.TrimSpace(d.Stderr())
	if len(tail) > 300 {
		tail = "..." + tail[len(tail)-300:]
	}
	return d.Fault(), strings.Join(strings.Fields(strings.ReplaceAll(tail, "\r", " ")), " ")
}
