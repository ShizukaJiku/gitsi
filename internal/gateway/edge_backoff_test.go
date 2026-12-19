package gateway

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/hubclient"
)

// A hub that is down or refuses is asked less and less often: not every two seconds for ever.
func TestEdgeLoopBacksOff(t *testing.T) {
	old := pause
	defer func() { pause = old }()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var waits []time.Duration
	pause = func(_ context.Context, d time.Duration) {
		if waits = append(waits, d/time.Second); len(waits) == 6 {
			cancel()
		}
	}
	r := &runtime{ctx: ctx}
	r.edgeLoop(func(context.Context) (*hubclient.Conn, error) { return nil, errors.New("no route") })
	if !slices.Equal(waits, []time.Duration{2, 4, 8, 16, 30, 30}) {
		t.Fatalf("seconds between attempts: %v", waits)
	}
	// a refusal does not change on its own, so it waits longer
	wait := time.Duration(0)
	for range 9 {
		wait = nextWait(wait, true)
	}
	if wait != 2*time.Minute {
		t.Fatalf("%v", wait)
	}
}
