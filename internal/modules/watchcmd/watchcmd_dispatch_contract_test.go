package watchcmd

import (
	"context"
	"io"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/desktop"
	"github.com/ShizukaJiku/gitsi/internal/module"
	"github.com/ShizukaJiku/gitsi/internal/watch"
)

func TestWatchCommandDispatchesAutostartAndTrayBeforeLocking(t *testing.T) {
	oldLock, oldDetach := lock, detach
	lockCalled, detachCalled := false, false
	lock = func() (func(), error) {
		lockCalled = true
		return func() {}, nil
	}
	detach = func(*module.Env) error {
		detachCalled = true
		return nil
	}
	t.Cleanup(func() { lock, detach = oldLock, oldDetach })

	env := &module.Env{Stdout: io.Discard, Stderr: io.Discard, Config: config.Default()}
	if err := watchCmd(context.Background(), env, []string{"-autostart", "on"}); err == nil || !strings.Contains(err.Error(), "for the hub") {
		t.Fatalf("edge autostart request = %v", err)
	}
	if lockCalled {
		t.Fatal("autostart request acquired the watch lock")
	}
	if err := watchCmd(context.Background(), env, []string{"-tray"}); err != nil {
		t.Fatalf("tray request = %v", err)
	}
	if !detachCalled || lockCalled {
		t.Fatalf("tray dispatch detach=%v lock=%v", detachCalled, lockCalled)
	}
}

func TestWatchCommandExplainsExistingInstance(t *testing.T) {
	old := lock
	lock = func() (func(), error) { return nil, desktop.ErrRunning }
	t.Cleanup(func() { lock = old })
	env := &module.Env{Stdout: io.Discard, Stderr: io.Discard, Config: config.Default()}
	err := watchCmd(context.Background(), env, nil)
	if err == nil || !strings.Contains(err.Error(), "already running") {
		t.Fatalf("watch with an existing instance = %v", err)
	}
}

// A watcher that outlives the command reads variables the next test replaces.
func TestWatchCommandWaitsForItsBinaryWatcher(t *testing.T) {
	oldLock, oldRun, oldWatcher := lock, runWatchClient, runWatchBinary
	t.Cleanup(func() { lock, runWatchClient, runWatchBinary = oldLock, oldRun, oldWatcher })
	var stopped atomic.Bool
	lock = func() (func(), error) { return func() {}, nil }
	runWatchClient = func(context.Context, *watch.Client) error { return nil }
	runWatchBinary = func(ctx context.Context, _ string, _ time.Duration, _ func()) {
		<-ctx.Done()
		time.Sleep(50 * time.Millisecond)
		stopped.Store(true)
	}
	env := &module.Env{Stdout: io.Discard, Stderr: io.Discard, Config: config.Default()}
	if err := watchCmd(t.Context(), env, nil); err != nil {
		t.Fatal(err)
	}
	if !stopped.Load() {
		t.Fatal("watchCmd returned with its binary watcher still running")
	}
}
