package transport

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/fault"
)

// How Hold's messages start: the tray reads them from the `gitsi svc up` it runs.
const (
	TunnelLost = "The tunnel was lost"
	TunnelBack = "The tunnel is open again"
)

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
// growing waits; say reports the drop and the return. It is an error when no tunnel ever opened, when trying again does not fix
// the failure, or when allowed, asked before each reopening, refuses (the user turned the feature off). sleep is Sleep, or a
// test's.
func Hold(ctx context.Context, tr Transport, forwards []Forward, allowed func() error, say func(string, ...any), sleep func(context.Context, time.Duration) bool) error {
	wait := time.Second
	worked := false
	for {
		started := time.Now()
		opened, err := holdOnce(ctx, tr, forwards, func() {
			if worked {
				say(TunnelBack)
			}
		})
		if ctx.Err() != nil {
			return nil
		}
		worked = worked || opened
		if !worked || fault.Permanent(err) {
			return err
		}
		if time.Since(started) > time.Minute {
			wait = time.Second
		}
		say(TunnelLost+" (%v); reconnecting in %s", err, wait)
		if !sleep(ctx, wait) {
			return nil
		}
		if err := allowed(); err != nil {
			return err
		}
		wait = min(wait*2, 30*time.Second)
	}
}

// holdOnce opens the tunnel, calls up when it works and returns whether it did and why it ended.
func holdOnce(ctx context.Context, tr Transport, forwards []Forward, up func()) (opened bool, err error) {
	t, err := tr.Forward(ctx, forwards)
	if err != nil {
		return false, err
	}
	var open <-chan struct{}
	if o, ok := t.(TunnelOpener); ok {
		open = o.Opened()
	}
	done := make(chan error, 1)
	go func() { done <- t.Wait() }()
	select {
	case <-open:
		opened = true
		up()
	case <-ctx.Done():
	case err = <-done:
		done <- err // for the wait below
	}
	select {
	case <-ctx.Done():
		_ = t.Close()
		<-done
		return opened, nil
	case err = <-done:
	}
	if !opened {
		select {
		case <-open: // it opened and dropped at once
			opened = true
		default:
		}
	}
	if err == nil {
		return opened, errors.New("ssh ended")
	}
	if td, ok := t.(TunnelDiagnostics); ok {
		if fe := td.Fault(); fe != nil {
			return opened, fe
		}
	}
	return opened, fmt.Errorf("ssh ended: %w", err)
}
