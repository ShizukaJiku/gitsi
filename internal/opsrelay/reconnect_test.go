package opsrelay

import (
	"context"
	"errors"
	"io"
	"net"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// Both sessions of the relay are dialed again with the same waits. The clock is the bubble's: nothing really waits.
func TestTheRelayDialsAgain(t *testing.T) {
	loops := map[string]struct {
		run func(*Relay, context.Context)
		old error
	}{"operations": {(*Relay).maintain, ErrNoOps}, "carrier": {(*Relay).maintainLink, ErrNoSessions}}
	for name, loop := range loops {
		for _, c := range []struct {
			what  string
			err   error // nil: a session that ends at once
			after time.Duration
			want  int32
		}{
			{"a hub that is off", errors.New("no route"), 3500 * time.Millisecond, 3}, // at 0, 1 and 3 s
			{"an older hub", loop.old, 9 * time.Minute, 1},
			{"an older hub, later", loop.old, 11 * time.Minute, 2},
			{"a session that ends", nil, 1500 * time.Millisecond, 2},
		} {
			t.Run(name+"/"+c.what, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					var dials atomic.Int32
					dial := func(context.Context) (io.ReadWriter, func(), error) {
						dials.Add(1)
						if c.err != nil {
							return nil, nil, c.err
						}
						near, far := net.Pipe()
						far.Close()
						return near, func() { near.Close() }, nil
					}
					ctx, cancel := context.WithCancel(t.Context())
					defer cancel()
					go loop.run(&Relay{Dial: dial, Link: dial}, ctx)
					time.Sleep(c.after)
					synctest.Wait()
					if got := dials.Load(); got != c.want {
						t.Errorf("%d dials after %s, want %d", got, c.after, c.want)
					}
				})
			})
		}
	}
}
