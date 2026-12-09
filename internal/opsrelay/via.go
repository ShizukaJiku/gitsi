package opsrelay

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/hubop"
	"github.com/ShizukaJiku/gitsi/internal/transport"
)

// Via is a transport.Caller for `gitsi __hub` calls: it hands the request to a running watch's relay and, when that cannot take it
// (no watch, another hub, no session, too busy), runs it through Inner (ssh) exactly as before. Only a request nothing has
// forwarded falls back: once the hub may have seen it, the failure is reported as an unanswered call, never repeated.
type Via struct {
	Inner transport.Caller
	Dir   string // DefaultDir
	Hub   string // HubID

	relayed atomic.Bool
}

// RemoteOS is the hub's system as the transport underneath knows it: hubop.Call builds the command for that system, and the
// fallback runs it through Inner.
func (v *Via) RemoteOS() string { return transport.OSOf(v.Inner) }

// Relayed says whether the last call went through the relay (diagnostics with -v).
func (v *Via) Relayed() bool { return v.relayed.Load() }

// Call implements transport.Caller. The command is not used when the relay serves the call: the relay only serves `__hub`.
func (v *Via) Call(ctx context.Context, command string, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	v.relayed.Store(false)
	body, err := io.ReadAll(io.LimitReader(stdin, hubop.MaxRequest+1))
	if err != nil {
		return 0, err
	}
	if len(body) <= hubop.MaxRequest {
		if code, handled, err := v.relay(ctx, body, stdout, stderr); handled {
			v.relayed.Store(true)
			return code, err
		}
	}
	return v.Inner.Call(ctx, command, bytes.NewReader(body), stdout, stderr)
}

// relay returns handled=false when nothing was forwarded to the hub.
func (v *Via) relay(ctx context.Context, body []byte, stdout, stderr io.Writer) (code int, handled bool, err error) {
	raw, rerr := os.ReadFile(filepath.Join(v.Dir, endpointName))
	var ep endpoint
	if rerr != nil || json.Unmarshal(raw, &ep) != nil || ep.Hub != v.Hub || ep.Port <= 0 || ep.Key == "" {
		return 0, false, nil
	}
	conn, derr := (&net.Dialer{Timeout: 500 * time.Millisecond}).DialContext(ctx, "tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(ep.Port)))
	if derr != nil {
		return 0, false, nil
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { conn.Close() }) // an interrupted command lets the relay cancel the operation
	defer stop()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	rd, enc := bufio.NewReader(conn), json.NewEncoder(conn)
	nonce := []byte(rand.Text())
	var proof struct {
		Proof string `json:"proof"`
	}
	// the relay proves it knows the key before the request is sent: a stale file whose port another process took gets nothing
	if enc.Encode(struct {
		Nonce string `json:"nonce"`
	}{string(nonce)}) != nil || readLine(rd, &proof, 256) != nil || !macOK(ep.Key, proof.Proof, nonce, []byte("relay")) {
		return 0, false, nil
	}
	if enc.Encode(struct {
		Body []byte `json:"body"`
		MAC  string `json:"mac"`
	}{body, mac(ep.Key, nonce, body)}) != nil {
		return 0, false, nil
	}
	// From here the relay has proved it is ours and has the request: unless it says it ran nothing, the hub may have seen it, so a
	// silence or a cut is an unanswered call and never a second try through ssh.
	for {
		var m message
		if err := readLine(rd, &m, 2*maxAnswer); err != nil {
			if cerr := ctx.Err(); cerr != nil {
				return 0, true, cerr
			}
			return 0, true, errors.New("the relay's connection ended before the hub answered")
		}
		switch m.T {
		case "go":
			_ = conn.SetDeadline(time.Time{})
		case "err":
			_, _ = stderr.Write(m.D)
		case "done":
			_, werr := stdout.Write(m.D)
			return 0, true, werr
		case "lost":
			return 0, true, errors.New("the session with the hub ended before it answered")
		default: // busy, unavailable, denied: the hub ran nothing
			return 0, false, nil
		}
	}
}
