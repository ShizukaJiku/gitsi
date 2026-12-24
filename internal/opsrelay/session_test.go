package opsrelay

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/fsx"
	"github.com/ShizukaJiku/gitsi/internal/gateway"
	"github.com/ShizukaJiku/gitsi/internal/hub"
	"github.com/ShizukaJiku/gitsi/internal/hubclient"
	"github.com/ShizukaJiku/gitsi/internal/proto"
)

// echoRouter answers each KindOK with the same payload, as a stand-in for the mailbox's request and answer.
type echoRouter struct{}

func (echoRouter) Handles(k proto.Kind) bool { return k == proto.KindOK }

func (echoRouter) Handle(_ context.Context, f proto.Frame, w io.Writer) error {
	return proto.WriteFrame(w, f)
}

// carrierRig is a hub whose serve loop carries sessions, and an edge relay that holds the carrier.
type carrierRig struct {
	dir    string
	ctx    context.Context
	inner  atomic.Int32 // inner sessions being served now
	served atomic.Int32 // inner sessions served in all
	links  atomic.Int32 // carriers the relay opened
	relay  *Relay
	stale  atomic.Bool // the hub's gitsi changed since its carrier started
}

const testHub = "u@h:22"

func newCarrierRig(t *testing.T, linkOK bool) *carrierRig {
	t.Helper()
	r := &carrierRig{dir: t.TempDir()}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	r.ctx = ctx
	inner := func(ctx context.Context, rw io.ReadWriter) error {
		r.inner.Add(1)
		r.served.Add(1)
		defer r.inner.Add(-1)
		return hub.Serve(ctx, rw, rw, hub.Config{Agent: "inner", Caps: []string{"echo"}, Handler: hub.Mux{echoRouter{}}})
	}
	relay := &Relay{Dir: r.dir, Hub: testHub,
		Dial: func(context.Context) (io.ReadWriter, func(), error) {
			return nil, nil, errors.New("operations are not under test")
		},
		Link: func(ctx context.Context) (io.ReadWriter, func(), error) {
			if !linkOK {
				return nil, nil, ErrNoSessions
			}
			r.links.Add(1)
			toHubR, toHubW := io.Pipe()
			toEdgeR, toEdgeW := io.Pipe()
			go func() {
				_ = hub.Serve(ctx, toHubR, toEdgeW, hub.Config{Agent: "outer", Caps: []string{SessionCap}, Handler: hub.Mux{Carrier{Serve: inner, Stale: r.stale.Load}}})
				toEdgeW.Close()
			}()
			rw := proto.ReadWriter{Reader: toEdgeR, Writer: toHubW}
			h, err := proto.ClientHello(rw, proto.Hello{Agent: "edge", Caps: []string{SessionCap}})
			if err != nil {
				return nil, nil, err
			}
			if len(h.Caps) != 1 || h.Caps[0] != SessionCap {
				return nil, nil, ErrNoSessions
			}
			if err := proto.WriteJSON(rw, proto.KindSession, struct{}{}); err != nil {
				return nil, nil, err
			}
			return rw, func() { toHubW.Close(); toEdgeR.Close() }, nil
		}}
	r.relay = relay
	go func() { _ = relay.Run(ctx) }()
	waitFor(t, func() bool { _, err := os.Stat(filepath.Join(r.dir, endpointName)); return err == nil })
	if linkOK {
		waitFor(t, func() bool { return relay.currentLink() != nil })
	}
	return r
}

func (r *carrierRig) open(t *testing.T) *hubclient.Conn {
	t.Helper()
	conn, ok := OpenSession(r.ctx, r.dir, testHub)
	if !ok {
		t.Fatal("the relay gave no session")
	}
	c, err := hubclient.Over(r.ctx, conn, "watch", "echo")
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func roundTrip(t *testing.T, c *hubclient.Conn, payload []byte) {
	t.Helper()
	if err := proto.WriteFrame(c.RW, proto.Frame{Kind: proto.KindOK, Payload: payload}); err != nil {
		t.Fatal(err)
	}
	f, err := proto.ReadFrame(c.RW)
	if err != nil || f.Kind != proto.KindOK || !bytes.Equal(f.Payload, payload) {
		t.Fatalf("answer kind %d, %d bytes, err %v", f.Kind, len(f.Payload), err)
	}
}

func TestACarriedSessionIsAWholeServeSession(t *testing.T) {
	r := newCarrierRig(t, true)
	c := r.open(t)
	defer c.Close()
	if c.Hello.Agent != "inner" || !c.Has("echo") || c.Has(SessionCap) || c.Method != "watch" {
		t.Fatalf("greeting %+v, method %q: it must be the inner session's, without a carrier inside", c.Hello, c.Method)
	}
	roundTrip(t, c, []byte("ping"))
}

func TestCarriedSessionsRunAtOnceOverOneCarrier(t *testing.T) {
	r := newCarrierRig(t, true)
	var wg sync.WaitGroup
	for i := range 6 {
		wg.Go(func() {
			c := r.open(t)
			defer c.Close()
			for j := range 5 {
				roundTrip(t, c, []byte{byte(i), byte(j)})
			}
		})
	}
	wg.Wait()
	if r.links.Load() != 1 || r.served.Load() != 6 {
		t.Fatalf("carriers %d, sessions %d: six sessions must share one carrier", r.links.Load(), r.served.Load())
	}
}

// Frames far larger than a stream's window cross both ways: the flow control of the gateway's streams carries them.
func TestACarriedSessionMovesLargeFrames(t *testing.T) {
	r := newCarrierRig(t, true)
	c := r.open(t)
	defer c.Close()
	big := bytes.Repeat([]byte("0123456789abcdef"), 1<<16) // 1 MiB
	for range 3 {
		roundTrip(t, c, big)
	}
}

func TestClosingTheCommandsEndEndsTheInnerSession(t *testing.T) {
	r := newCarrierRig(t, true)
	c := r.open(t)
	roundTrip(t, c, []byte("x"))
	if r.inner.Load() != 1 {
		t.Fatalf("inner sessions %d", r.inner.Load())
	}
	c.Close()
	waitFor(t, func() bool { return r.inner.Load() == 0 })
}

func TestWithoutACarrierTheCommandGoesThroughSSH(t *testing.T) {
	r := newCarrierRig(t, false)
	if conn, ok := OpenSession(r.ctx, r.dir, testHub); ok {
		conn.Close()
		t.Fatal("a relay without a carrier must say it cannot, so the command uses ssh")
	}
}

func TestAnotherHubsCarrierIsNotUsed(t *testing.T) {
	r := newCarrierRig(t, true)
	if conn, ok := OpenSession(r.ctx, r.dir, "someone@else:22"); ok {
		conn.Close()
		t.Fatal("a session must never go to another hub")
	}
}

func TestNoEndpointMeansSSH(t *testing.T) {
	if conn, ok := OpenSession(context.Background(), t.TempDir(), testHub); ok {
		conn.Close()
		t.Fatal("no watch, no session")
	}
}

// A watch from before sessions would take the request for an operation: its endpoint does not say Sessions, so it is never asked.
func TestAnOlderWatchIsNotAskedForASession(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	var accepted atomic.Int32
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			accepted.Add(1)
			c.Close()
		}
	}()
	dir := t.TempDir()
	data, _ := json.Marshal(map[string]any{"hub": testHub, "port": ln.Addr().(*net.TCPAddr).Port, "key": "k"})
	if err := fsx.WriteFileAtomic(filepath.Join(dir, endpointName), data, 0o600); err != nil {
		t.Fatal(err)
	}
	if conn, ok := OpenSession(context.Background(), dir, testHub); ok || accepted.Load() != 0 {
		if conn != nil {
			conn.Close()
		}
		t.Fatalf("ok=%v, connections %d", ok, accepted.Load())
	}
}

func TestTheCarrierServesOnlyServeSessions(t *testing.T) {
	toHubR, toHubW := io.Pipe()
	toEdgeR, toEdgeW := io.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var served atomic.Int32
	go func() {
		_ = Carrier{Serve: func(context.Context, io.ReadWriter) error { served.Add(1); return nil }}.HandleSession(ctx, proto.Frame{Kind: proto.KindSession}, toHubR, toEdgeW)
		toEdgeW.Close()
	}()
	link := gateway.NewLink(proto.ReadWriter{Reader: toEdgeR, Writer: toHubW}, func() { toHubW.Close() })
	go func() { _ = link.Serve(ctx, nil) }()
	if s, err := link.Open(ctx, "tcp:somewhere"); err == nil || served.Load() != 0 {
		if s != nil {
			s.Close()
		}
		t.Fatalf("err=%v served=%d: any target but serve must be refused", err, served.Load())
	}
}

// Leaving the tunnel does not cut what the carrier carries: a draining carrier gives no new session (the command goes through
// ssh, by the new route) and closes once its last session ends.
func TestADrainedCarrierClosesAfterItsSessions(t *testing.T) {
	r := newCarrierRig(t, true)
	c := r.open(t)
	closed := make(chan struct{})
	var once sync.Once
	r.relay.Drain(func() { once.Do(func() { close(closed) }) })
	if conn, ok := OpenSession(r.ctx, r.dir, testHub); ok {
		conn.Close()
		t.Fatal("a draining carrier gives no new session")
	}
	roundTrip(t, c, []byte("still carried"))
	select {
	case <-closed:
		t.Fatal("closed while a session was open")
	default:
	}
	c.Close()
	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Fatal("not closed after its last session")
	}
}

// A carrier whose hub changed (its gitsi updated, its configuration edited) gives no session: its serve loop would answer with
// the old version and layout, so the command goes through ssh and gets the new one.
func TestAStaleCarrierGivesNoSession(t *testing.T) {
	r := newCarrierRig(t, true)
	c := r.open(t)
	c.Close()
	r.stale.Store(true)
	if conn, ok := OpenSession(r.ctx, r.dir, testHub); ok {
		conn.Close()
		t.Fatal("a stale carrier gives no session")
	}
	// and the relay leaves it: the next connection reaches the hub of now
	r.stale.Store(false)
	waitFor(t, func() bool { return r.links.Load() == 2 && r.relay.currentLink() != nil })
	r.open(t).Close()
}
