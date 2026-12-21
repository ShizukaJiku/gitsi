package par

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

func TestEachRunsAllWithinTheLimit(t *testing.T) {
	var running, peak, done atomic.Int32
	err := Each(context.Background(), 3, 12, func(context.Context, int) error {
		now := running.Add(1)
		for {
			old := peak.Load()
			if now <= old || peak.CompareAndSwap(old, now) {
				break
			}
		}
		time.Sleep(20 * time.Millisecond)
		running.Add(-1)
		done.Add(1)
		return nil
	})
	if err != nil || done.Load() != 12 || peak.Load() > 3 || peak.Load() < 2 {
		t.Fatalf("err=%v done=%d peak=%d", err, done.Load(), peak.Load())
	}
}

func TestEachStopsAtTheFirstFailure(t *testing.T) {
	boom := errors.New("boom")
	var started atomic.Int32
	err := Each(context.Background(), 2, 50, func(ctx context.Context, i int) error {
		started.Add(1)
		if i == 0 {
			return boom
		}
		<-ctx.Done() // the failure cancels the others
		return ctx.Err()
	})
	if !errors.Is(err, boom) || started.Load() > 3 {
		t.Fatalf("err=%v started=%d", err, started.Load())
	}
}

// nil means that every task ran: a caller that was cancelled must not read it after some of them.
func TestEachReportsThatTheCallerWasCancelled(t *testing.T) {
	for _, stopAt := range []int32{0, 3} { // before the first task, and while the third runs
		ctx, cancel := context.WithCancel(context.Background())
		if stopAt == 0 {
			cancel()
		}
		var ran atomic.Int32
		err := Each(ctx, 0, 50, func(context.Context, int) error { // a limit below 1 is one at a time
			if ran.Add(1) == stopAt {
				cancel()
			}
			return nil
		})
		cancel()
		if !errors.Is(err, context.Canceled) || ran.Load() != stopAt {
			t.Errorf("cancelled at %d: %v after %d tasks", stopAt, err, ran.Load())
		}
	}
}
