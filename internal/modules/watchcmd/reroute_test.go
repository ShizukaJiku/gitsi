package watchcmd

import (
	"bytes"
	"context"
	"io"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type recheckTr struct{ back atomic.Bool }

func (t *recheckTr) Recheck(context.Context) bool { return t.back.Swap(false) }
func (t *recheckTr) Tunneling() bool              { return true }

// Back on the hub's network, watch closes its sessions so they reconnect directly; until then, and for sessions already closed
// by their own loop, nothing is touched.
func TestWatchLeavesTheTunnelWhenTheHubAnswersAgain(t *testing.T) {
	old := routeCheckEvery
	routeCheckEvery = 5 * time.Millisecond
	t.Cleanup(func() { routeCheckEvery = old })
	var mu sync.Mutex
	closed := map[string]int{}
	fake := func(name string) dialer {
		return func(context.Context) (io.ReadWriter, func(), error) {
			return &bytes.Buffer{}, func() { mu.Lock(); closed[name]++; mu.Unlock() }, nil
		}
	}
	count := func(name string) int { mu.Lock(); defer mu.Unlock(); return closed[name] }
	r := &rerouter{}
	_, closeNotices, _ := r.track(fake("notices"))(context.Background())
	_, _, _ = r.track(fake("carrier"))(context.Background())
	_, closeOps, _ := r.track(fake("ops"))(context.Background())
	closeOps() // its loop ended it already: it is not closed again
	tr := &recheckTr{}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var logged atomic.Int32
	done := make(chan struct{})
	go func() { r.run(ctx, tr, func(string, ...any) { logged.Add(1) }); close(done) }()
	time.Sleep(30 * time.Millisecond)
	if count("notices")+count("carrier") != 0 {
		t.Fatal("still through the tunnel: nothing is closed")
	}
	tr.back.Store(true)
	for deadline := time.Now().Add(5 * time.Second); count("carrier") == 0 && time.Now().Before(deadline); {
		time.Sleep(5 * time.Millisecond)
	}
	if count("notices") != 1 || count("carrier") != 1 || count("ops") != 1 || logged.Load() != 1 {
		t.Fatalf("closed %v, logged %d", closed, logged.Load())
	}
	closeNotices() // its loop closes it too after the reconnection: once is enough
	if count("notices") != 1 {
		t.Fatal("a session is closed once")
	}
	cancel()
	<-done
	// a transport that cannot leave a tunnel makes run return at once
	r.run(context.Background(), struct{}{}, nil)
}
