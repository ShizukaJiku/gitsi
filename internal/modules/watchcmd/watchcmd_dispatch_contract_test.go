package watchcmd

import (
	"context"
	"io"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/desktop"
	"github.com/ShizukaJiku/gitsi/internal/module"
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
