package devstackcmd

import (
	"context"
	"testing"
	"time"
)

func TestSleepCtxReportsTimerOrCancellation(t *testing.T) {
	if !sleepCtx(context.Background(), 0) {
		t.Fatal("elapsed timer was not reported")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if sleepCtx(ctx, time.Hour) {
		t.Fatal("canceled context reported a completed wait")
	}
}
