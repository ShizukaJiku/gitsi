package transport

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/fault"
)

// holdGrace is how long a first tunnel must live for its end to count as a drop and not as a failure to open it: longer than ssh
// takes to give up on a hub that does not answer. A variable for tests.
var holdGrace = ConnectTimeout + 5*time.Second

// Sleep waits d; false when ctx ended first.
func Sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// Hold keeps forwards open until ctx ends (nil). A tunnel that drops is reopened, by whatever way the hub answers then, after
// growing waits that say reports. One that never worked, or that trying again does not fix, is an error. sleep is Sleep, or a
// test's.
func Hold(ctx context.Context, tr Transport, forwards []Forward, say func(string, ...any), sleep func(context.Context, time.Duration) bool) error {
	wait := time.Second
	for attempt := 0; ; attempt++ {
		started := time.Now()
		err := holdOnce(ctx, tr, forwards)
		if ctx.Err() != nil {
			return nil
		}
		if attempt == 0 && time.Since(started) < holdGrace || fault.Permanent(err) {
			return err
		}
		if time.Since(started) > time.Minute {
			wait = time.Second
		}
		say("The tunnel was lost (%v); reconnecting in %s", err, wait)
		if !sleep(ctx, wait) {
			return nil
		}
		wait = min(wait*2, 30*time.Second)
	}
}

// holdOnce opens the tunnel and returns why it ended.
func holdOnce(ctx context.Context, tr Transport, forwards []Forward) error {
	t, err := tr.Forward(ctx, forwards)
	if err != nil {
		return err
	}
	done := make(chan error, 1)
	go func() { done <- t.Wait() }()
	select {
	case <-ctx.Done():
		_ = t.Close()
		<-done
		return nil
	case err = <-done:
	}
	if err == nil {
		return errors.New("ssh ended")
	}
	if td, ok := t.(TunnelDiagnostics); ok {
		if fe := td.Fault(); fe != nil {
			return fe
		}
	}
	return fmt.Errorf("ssh ended: %w", err)
}
