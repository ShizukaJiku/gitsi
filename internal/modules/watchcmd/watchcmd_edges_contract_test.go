package watchcmd

import (
	"context"
	"errors"
	"io"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/module"
)

func TestWatchCommandRejectsInvalidFlagsAndUnexpectedArguments(t *testing.T) {
	env := &module.Env{Stdout: io.Discard, Stderr: io.Discard, Config: config.Default()}
	if err := watchCmd(context.Background(), env, []string{"-tray=not-a-bool"}); err == nil {
		t.Fatal("invalid bool flag succeeded")
	}
	if err := watchCmd(context.Background(), env, []string{"unexpected"}); err == nil || !strings.Contains(err.Error(), "usage: gitsi watch") {
		t.Fatalf("unexpected argument error = %v", err)
	}
}

func TestWatchCommandReturnsLockFailure(t *testing.T) {
	want := errors.New("lock service failed")
	old := lock
	lock = func() (func(), error) { return nil, want }
	t.Cleanup(func() { lock = old })
	env := &module.Env{Stdout: io.Discard, Stderr: io.Discard, Config: config.Default()}
	if err := watchCmd(context.Background(), env, nil); !errors.Is(err, want) {
		t.Fatalf("watch lock error = %v", err)
	}
}

func TestWatchBinaryIgnoresMissingAndUnreadablePaths(t *testing.T) {
	changed := false
	runWatchBinary(context.Background(), filepath.Join(t.TempDir(), "missing-binary"), time.Millisecond, func() { changed = true })
	runWatchBinary(context.Background(), t.TempDir(), time.Millisecond, func() { changed = true })
	if changed {
		t.Fatal("watchBinary reported a change for an unreadable initial path")
	}
}
