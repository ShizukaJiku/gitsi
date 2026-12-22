package transport

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/fault"
)

type heldTunnel struct {
	ended  chan error
	why    *fault.Error
	opened chan struct{} // closed: it worked
}

func (f heldTunnel) Wait() error             { return <-f.ended }
func (f heldTunnel) Close() error            { f.ended <- nil; return nil }
func (f heldTunnel) Fault() *fault.Error     { return f.why }
func (f heldTunnel) Opened() <-chan struct{} { return f.opened }

// tunnels hands out the scripted tunnels, one per Forward call.
type tunnels struct {
	Transport
	script []func() (Tunnel, error)
	calls  []Forward
}

func (t *tunnels) Forward(_ context.Context, f []Forward) (Tunnel, error) {
	t.calls = append(t.calls, f...)
	next := t.script[0]
	t.script = t.script[1:]
	return next()
}

// failed is a tunnel that never opened; dropped is one that worked first.
func failed(why *fault.Error) func() (Tunnel, error) {
	ended := make(chan error, 1)
	ended <- errors.New("exit status 255")
	return func() (Tunnel, error) { return heldTunnel{ended: ended, why: why}, nil }
}

func dropped(why *fault.Error) func() (Tunnel, error) {
	return func() (Tunnel, error) {
		t, _ := failed(why)()
		h := t.(heldTunnel)
		h.opened = worked()
		return h, nil
	}
}

func worked() chan struct{} { c := make(chan struct{}); close(c); return c }

func yes() error { return nil }

var held = []Forward{{LocalPort: 5005, RemotePort: 5006}}

func TestHoldReconnectsAndStopsWithTheUser(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	tr := &tunnels{script: []func() (Tunnel, error){
		dropped(fault.New(fault.Unreachable, "gone", "")),
		func() (Tunnel, error) { return nil, errors.New("no network yet") },
		func() (Tunnel, error) { return heldTunnel{ended: make(chan error, 1), opened: worked()}, nil },
	}}
	var said []string
	var waits []time.Duration
	err := Hold(ctx, tr, held, yes, func(s string, _ ...any) {
		if said = append(said, s); s == TunnelBack {
			cancel() // Ctrl+C once it is back
		}
	}, func(_ context.Context, d time.Duration) bool {
		waits = append(waits, d)
		return true
	})
	if err != nil || len(said) != 3 || said[2] != TunnelBack || len(waits) != 2 || waits[0] != time.Second || waits[1] != 2*time.Second || len(tr.calls) != 3 || tr.calls[2] != held[0] {
		t.Fatalf("err=%v said=%q waits=%v forwards=%+v", err, said, waits, tr.calls)
	}
}

// A tunnel that never worked, or a failure that trying again does not fix, ends at once.
func TestHoldGivesUp(t *testing.T) {
	never := func(context.Context, time.Duration) bool { t.Error("it must not wait"); return false }
	quiet := func(string, ...any) {}
	first := &tunnels{script: []func() (Tunnel, error){failed(fault.New(fault.Unreachable, "off", ""))}}
	if err := Hold(t.Context(), first, held, yes, quiet, never); err == nil || err.Error() != "off" {
		t.Fatalf("first: %v", err)
	}
	refused := &tunnels{script: []func() (Tunnel, error){dropped(fault.New(fault.Auth, "key", ""))}}
	if err := Hold(t.Context(), refused, held, yes, quiet, never); err == nil || err.Error() != "key" {
		t.Fatalf("refused: %v", err)
	}
	off := errors.New("feature off")
	turnedOff := &tunnels{script: []func() (Tunnel, error){dropped(nil)}}
	now := func(context.Context, time.Duration) bool { return true }
	if err := Hold(t.Context(), turnedOff, held, func() error { return off }, quiet, now); !errors.Is(err, off) || len(turnedOff.calls) != 1 {
		t.Fatalf("turned off: %v, %d tunnels", err, len(turnedOff.calls))
	}
}
