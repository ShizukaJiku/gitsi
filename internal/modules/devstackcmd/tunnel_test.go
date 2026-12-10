package devstackcmd

import (
	"context"
	"errors"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/transport"
)

type fakeTunnel struct{ ended chan error }

func (f fakeTunnel) Wait() error  { return <-f.ended }
func (f fakeTunnel) Close() error { f.ended <- nil; return nil }

// tunnels hands out the scripted tunnels, one per Forward call.
type tunnels struct {
	transport.Transport
	script []func() (transport.Tunnel, error)
	calls  []transport.Forward
	opened chan struct{} // receives one value per Forward call
}

func (t *tunnels) Forward(_ context.Context, f []transport.Forward) (transport.Tunnel, error) {
	t.calls = append(t.calls, f...)
	if t.opened != nil {
		t.opened <- struct{}{}
	}
	next := t.script[0]
	t.script = t.script[1:]
	return next()
}

func TestTunnelReconnectsAndStopsWithTheUser(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	drops := make(chan error, 1)
	drops <- errors.New("connection reset")
	second := make(chan error, 1)
	tr := &tunnels{script: []func() (transport.Tunnel, error){
		func() (transport.Tunnel, error) { return fakeTunnel{drops}, nil },
		func() (transport.Tunnel, error) { return fakeTunnel{second}, nil },
	}, opened: make(chan struct{}, 2)}
	tunnelGrace = 0
	t.Cleanup(func() { tunnelGrace = 5 * time.Second })
	var said, waits int
	go func() {
		<-tr.opened
		<-tr.opened
		cancel() // Ctrl+C once the second tunnel is open
	}()
	err := holdTunnel(ctx, tr, 5005, 5006, func(string, ...any) { said++ }, func(_ context.Context, d time.Duration) bool {
		if d != time.Second {
			t.Errorf("first wait = %v", d)
		}
		waits++
		return true
	})
	if err != nil || said != 1 || waits != 1 || len(tr.calls) != 2 || tr.calls[0].LocalPort != 5005 || tr.calls[0].RemotePort != 5006 {
		t.Fatalf("err=%v said=%d waits=%d forwards=%+v", err, said, waits, tr.calls)
	}
}

func TestTunnelThatNeverOpensIsAnError(t *testing.T) {
	tr := &tunnels{script: []func() (transport.Tunnel, error){func() (transport.Tunnel, error) { return nil, errors.New("refused") }}}
	err := holdTunnel(t.Context(), tr, 5005, 5006, func(string, ...any) {}, sleepCtx)
	if err == nil || !strings.Contains(err.Error(), "could not open the tunnel") {
		t.Fatalf("%v", err)
	}
}

func TestFreeLoopbackPortFallsBack(t *testing.T) {
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	busy := l.Addr().(*net.TCPAddr).Port
	got, err := freeLoopbackPort(busy)
	if err != nil || got == busy || got == 0 {
		t.Fatalf("a busy port must give another: %d %v", got, err)
	}
}
