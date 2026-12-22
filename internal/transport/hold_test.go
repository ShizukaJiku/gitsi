package transport

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/fault"
)

type heldTunnel struct {
	ended chan error
	why   *fault.Error
}

func (f heldTunnel) Wait() error         { return <-f.ended }
func (f heldTunnel) Close() error        { f.ended <- nil; return nil }
func (f heldTunnel) Fault() *fault.Error { return f.why }

// tunnels hands out the scripted tunnels, one per Forward call.
type tunnels struct {
	Transport
	script []func() (Tunnel, error)
	calls  []Forward
	opened chan struct{} // receives one value per Forward call
}

func (t *tunnels) Forward(_ context.Context, f []Forward) (Tunnel, error) {
	t.calls = append(t.calls, f...)
	if t.opened != nil {
		t.opened <- struct{}{}
	}
	next := t.script[0]
	t.script = t.script[1:]
	return next()
}

func dropped(why *fault.Error) func() (Tunnel, error) {
	ended := make(chan error, 1)
	ended <- errors.New("exit status 255")
	return func() (Tunnel, error) { return heldTunnel{ended, why}, nil }
}

func noGrace(t *testing.T) {
	old := holdGrace
	holdGrace = 0
	t.Cleanup(func() { holdGrace = old })
}

var held = []Forward{{LocalPort: 5005, RemotePort: 5006}}

func TestHoldReconnectsAndStopsWithTheUser(t *testing.T) {
	noGrace(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	tr := &tunnels{script: []func() (Tunnel, error){
		dropped(fault.New(fault.Unreachable, "gone", "")),
		func() (Tunnel, error) { return nil, errors.New("no network yet") },
		func() (Tunnel, error) { return heldTunnel{ended: make(chan error, 1)}, nil },
	}, opened: make(chan struct{}, 3)}
	go func() {
		for range 3 {
			<-tr.opened
		}
		cancel() // Ctrl+C once the last tunnel is open
	}()
	said := 0
	var waits []time.Duration
	err := Hold(ctx, tr, held, func(string, ...any) { said++ }, func(_ context.Context, d time.Duration) bool {
		waits = append(waits, d)
		return true
	})
	if err != nil || said != 2 || len(waits) != 2 || waits[0] != time.Second || waits[1] != 2*time.Second || len(tr.calls) != 3 || tr.calls[2] != held[0] {
		t.Fatalf("err=%v said=%d waits=%v forwards=%+v", err, said, waits, tr.calls)
	}
}

// A tunnel that never worked, or a failure that trying again does not fix, ends at once.
func TestHoldGivesUp(t *testing.T) {
	never := func(context.Context, time.Duration) bool { t.Error("it must not wait"); return false }
	quiet := func(string, ...any) {}
	first := &tunnels{script: []func() (Tunnel, error){dropped(fault.New(fault.Unreachable, "off", ""))}}
	if err := Hold(t.Context(), first, held, quiet, never); err == nil || err.Error() != "off" {
		t.Fatalf("first: %v", err)
	}
	noGrace(t)
	refused := &tunnels{script: []func() (Tunnel, error){dropped(fault.New(fault.Auth, "key", ""))}}
	if err := Hold(t.Context(), refused, held, quiet, never); err == nil || err.Error() != "key" {
		t.Fatalf("refused: %v", err)
	}
}
