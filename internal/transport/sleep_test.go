package transport

import (
	"context"
	"testing"
	"time"
)

func TestSleepReportsTimerOrCancellation(t *testing.T) {
	if !Sleep(context.Background(), 0) {
		t.Fatal("elapsed timer was not reported")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if Sleep(ctx, time.Hour) {
		t.Fatal("canceled context reported a completed wait")
	}
}
