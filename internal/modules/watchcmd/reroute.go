package watchcmd

import (
	"context"
	"io"
	"sync"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/transport"
)

// routeCheckEvery is how often watch, while its sessions go through the hub's tunnel, asks whether the hub's network answers
// again. It is half of how long an edge remembers the tunnel (10 minutes), so the memory never runs out while watch runs and no
// command waits for the LAN first (D48). A variable for tests.
var routeCheckEvery = 5 * time.Minute

// dialer opens one of watch's sessions with the hub: the notices, the quick operations, the carrier of short sessions.
type dialer = func(ctx context.Context) (io.ReadWriter, func(), error)

// rerouter brings watch's sessions back from the tunnel. A session keeps the route it opened with until it ends, so once the
// hub's address answers again they are closed, and each one reconnects on its own the way its loop always does: directly.
type rerouter struct {
	mu   sync.Mutex
	next int
	open map[int]func()
}

// track wraps dial so that the sessions it opens can be closed by closeAll.
func (r *rerouter) track(dial dialer) dialer { return r.drained(dial, nil) }

// drained is track for a session that carries others: closeAll hands its close to drain, which runs it once what it carries
// ended, instead of cutting it. nil drain closes at once.
func (r *rerouter) drained(dial dialer, drain func(closeFn func())) dialer {
	return func(ctx context.Context) (io.ReadWriter, func(), error) {
		rw, closeFn, err := dial(ctx)
		if err != nil {
			return rw, closeFn, err
		}
		var once sync.Once
		r.mu.Lock()
		if r.open == nil {
			r.open = map[int]func(){}
		}
		id := r.next
		r.next++
		closeOnce := func() { once.Do(closeFn) }
		r.open[id] = closeOnce
		if drain != nil {
			r.open[id] = func() { drain(closeOnce) }
		}
		r.mu.Unlock()
		return rw, func() {
			r.mu.Lock()
			delete(r.open, id)
			r.mu.Unlock()
			closeOnce()
		}, nil
	}
}

// closeAll closes the sessions open now; their loops open them again.
func (r *rerouter) closeAll() {
	r.mu.Lock()
	open := make([]func(), 0, len(r.open))
	for id, c := range r.open {
		open = append(open, c)
		delete(r.open, id)
	}
	r.mu.Unlock()
	for _, c := range open {
		c()
	}
}

// run asks, every routeCheckEvery, whether the transport can leave the tunnel (it only asks while it goes through it), and
// closes the sessions when it can. Without that ability (no tunnel configured, a test transport) it does nothing.
func (r *rerouter) run(ctx context.Context, tr any, logf func(format string, a ...any)) {
	t, ok := tr.(transport.Router)
	if !ok {
		return
	}
	tick := time.NewTicker(routeCheckEvery)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			if t.Recheck(ctx) {
				logf("the hub's network answers again: reconnecting directly, without the tunnel")
				r.closeAll()
			}
		}
	}
}
