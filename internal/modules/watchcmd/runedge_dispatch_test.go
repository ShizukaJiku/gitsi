package watchcmd

import (
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/clip"
	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/desktop"
	"github.com/ShizukaJiku/gitsi/internal/module"
	"github.com/ShizukaJiku/gitsi/internal/watch"
)

func TestRunEdgeDispatchesEventsAndReturnsClientResult(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	cfg := config.Default()
	cfg.Policy.AllowClip = false
	cfg.Policy.Audit = false
	env := &module.Env{Config: cfg, Stdout: io.Discard, Stderr: io.Discard}
	s, err := newSession(env, false)
	if err != nil {
		t.Fatal(err)
	}
	defer s.close()

	wantErr := errors.New("test client result")
	oldRun := runWatchClient
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	runWatchClient = func(ctx context.Context, c *watch.Client) error {
		defer cancel()
		if c.Clip != nil || c.OnClip != nil {
			t.Fatal("clipboard callbacks configured while sharing is disabled")
		}
		if c.Quit != "Ctrl+C to quit." || c.StatePath == "" {
			t.Fatalf("client session hints: quit=%q state=%q", c.Quit, c.StatePath)
		}
		s.mu.Lock()
		s.closing = true // keep the event refresh work from starting background commands
		s.mu.Unlock()
		for _, event := range []watch.Event{{Type: watch.EvOutbox}, {Type: watch.EvJobDone}, {Type: watch.EvRepo}, {Type: watch.EvHello}} {
			if c.React(ctx, event) {
				t.Fatalf("event %q requested an unexpected restart", event.Type)
			}
		}
		c.State(true)
		c.State(false)
		return wantErr
	}
	t.Cleanup(func() { runWatchClient = oldRun })

	if err := s.runEdge(ctx); !errors.Is(err, wantErr) {
		t.Fatalf("runEdge error = %v, want %v", err, wantErr)
	}
}

func TestWatchCommandRunsEdgeAndReleasesLock(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	cfg := config.Default()
	cfg.Policy.AllowClip = false
	cfg.Policy.Audit = false
	env := &module.Env{Config: cfg, Stdout: io.Discard, Stderr: io.Discard}

	oldLock, oldRun := lock, runWatchClient
	released := false
	lock = func() (func(), error) { return func() { released = true }, nil }
	runWatchClient = func(context.Context, *watch.Client) error { return nil }
	t.Cleanup(func() {
		lock = oldLock
		runWatchClient = oldRun
	})
	if err := watchCmd(context.Background(), env, nil); err != nil {
		t.Fatalf("watch command: %v", err)
	}
	if !released {
		t.Fatal("watch command did not release its lock")
	}
}

func TestRunEdgeTrayEventsNotifyAndRefresh(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	env := edgeEnv(t, "take")
	env.Config.Watch.Notify = true
	u, _ := fakeDesktop(t, nil)
	s, err := newSession(env, false)
	if err != nil {
		t.Fatal(err)
	}
	s.tray = true
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	oldRun := runWatchClient
	runWatchClient = func(ctx context.Context, c *watch.Client) error {
		for _, e := range []watch.Event{
			{Type: watch.EvDevstack, Name: "api"},
			{Type: watch.EvOutbox},
			{Type: watch.EvJobDone},
			{Type: watch.EvRepo},
		} {
			if c.React(ctx, e) {
				t.Fatalf("event %q unexpectedly requested a restart", e.Type)
			}
		}
		return nil
	}
	t.Cleanup(func() { runWatchClient = oldRun })
	if err := s.runEdge(ctx); err != nil {
		t.Fatal(err)
	}
	cancel()
	s.close() // wait for the background refreshes started by the event dispatcher
	u.mu.Lock()
	notes := append([]string(nil), u.notes...)
	u.mu.Unlock()
	if len(notes) == 0 || !strings.Contains(strings.Join(notes, "\n"), "gitsi: devstack: api is deployed") {
		t.Fatalf("tray notifications = %v", notes)
	}
}

func TestRunEdgeReturnsTrayStartupError(t *testing.T) {
	env := edgeEnv(t)
	s, err := newSession(env, false)
	if err != nil {
		t.Fatal(err)
	}
	s.tray = true
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	want := errors.New("desktop startup failed")
	oldStart, oldRun := startUI, runWatchClient
	startUI = func(_ desktop.Options) (ui, error, error) { return nil, nil, want }
	runWatchClient = func(context.Context, *watch.Client) error {
		t.Fatal("watch client ran after UI startup failed")
		return nil
	}
	t.Cleanup(func() { startUI, runWatchClient = oldStart, oldRun })
	if err := s.runEdge(ctx); !errors.Is(err, want) {
		t.Fatalf("runEdge error = %v, want %v", err, want)
	}
	s.close()
}

func TestRunEdgeReceivesHubClipboardItems(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	env := edgeEnv(t)
	env.Config.Policy.AllowClip = true
	_, board := fakeDesktop(t, nil)
	s, err := newSession(env, false)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	data := []byte("clipboard from hub")
	item := clip.Item{ID: strings.Repeat("a", 32), Kind: clip.KindText, Size: int64(len(data)), SHA256: clip.Sum(data), Origin: clip.OriginHub}
	oldRun := runWatchClient
	runWatchClient = func(ctx context.Context, c *watch.Client) error {
		if c.Clip == nil || c.OnClip == nil {
			t.Fatal("clipboard callbacks were not installed")
		}
		c.OnClip(ctx, item, data)
		return nil
	}
	t.Cleanup(func() { runWatchClient = oldRun })
	if err := s.runEdge(ctx); err != nil {
		t.Fatal(err)
	}
	cancel()
	s.close()
	if got := board.text(); got != string(data) {
		t.Fatalf("received clipboard text = %q, want %q", got, data)
	}
}

func TestWatchCommandReleasesLockWhenTrayLogCannotOpen(t *testing.T) {
	cacheFile := t.TempDir() + string(os.PathSeparator) + "cache-file"
	if err := os.WriteFile(cacheFile, []byte("file"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Each platform's user cache path is rooted in one of these environment values.
	t.Setenv("HOME", cacheFile)
	t.Setenv("USERPROFILE", cacheFile)
	t.Setenv("LOCALAPPDATA", cacheFile)
	t.Setenv("XDG_CACHE_HOME", cacheFile)
	t.Setenv(childEnv, "1") // exercise the child path instead of starting a detached tray process
	oldLock := lock
	released := false
	lock = func() (func(), error) { return func() { released = true }, nil }
	t.Cleanup(func() { lock = oldLock })
	env := &module.Env{Config: config.Default(), Stdout: io.Discard, Stderr: io.Discard}
	if err := watchCmd(context.Background(), env, []string{"-tray"}); err == nil {
		t.Fatal("watch succeeded after opening its log failed")
	}
	if !released {
		t.Fatal("watch did not release its lock after session creation failed")
	}
}

func TestWatchCommandRestartsAfterClientRequestsRestart(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv(childEnv, "1")
	cfg := config.Default()
	cfg.Role = config.RoleEdge
	cfg.Policy.AllowClip = false
	cfg.Policy.Audit = false
	env := &module.Env{Config: cfg, Stdout: io.Discard, Stderr: io.Discard}
	oldLock, oldRun, oldRestart, oldCheck := lock, runWatchClient, restartSelf, binaryCheckEvery
	released, restarted := false, false
	want := errors.New("restart result")
	lock = func() (func(), error) { return func() { released = true }, nil }
	runWatchClient = func(context.Context, *watch.Client) error { return watch.ErrRestart }
	restartSelf = func(_ *module.Env, tray bool) error {
		restarted = true
		if tray {
			t.Fatal("terminal watch restarted as tray")
		}
		return want
	}
	binaryCheckEvery = time.Hour
	t.Cleanup(func() {
		lock, runWatchClient, restartSelf, binaryCheckEvery = oldLock, oldRun, oldRestart, oldCheck
	})
	if err := watchCmd(context.Background(), env, nil); !errors.Is(err, want) {
		t.Fatalf("watch restart error = %v, want %v", err, want)
	}
	if !released || !restarted {
		t.Fatalf("lock released=%v restarted=%v", released, restarted)
	}
}

func TestWatchCommandRestartsWhenExecutableChanges(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	cfg := config.Default()
	cfg.Role = config.RoleEdge
	cfg.Policy.AllowClip = false
	cfg.Policy.Audit = false
	env := &module.Env{Config: cfg, Stdout: io.Discard, Stderr: io.Discard}
	oldLock, oldRun, oldWatcher, oldRestart := lock, runWatchClient, runWatchBinary, restartSelf
	released, restarted := false, false
	lock = func() (func(), error) { return func() { released = true }, nil }
	runWatchBinary = func(_ context.Context, _ string, _ time.Duration, changed func()) { changed() }
	runWatchClient = func(ctx context.Context, _ *watch.Client) error {
		<-ctx.Done()
		return nil
	}
	restartSelf = func(_ *module.Env, tray bool) error {
		restarted = true
		if tray {
			t.Fatal("terminal watch restarted as tray")
		}
		return nil
	}
	t.Cleanup(func() { lock, runWatchClient, runWatchBinary, restartSelf = oldLock, oldRun, oldWatcher, oldRestart })
	if err := watchCmd(context.Background(), env, nil); err != nil {
		t.Fatalf("watch command: %v", err)
	}
	if !released || !restarted {
		t.Fatalf("lock released=%v restarted=%v", released, restarted)
	}
}

func TestEdgesCommandReturnsInvalidStateGlobError(t *testing.T) {
	cfg := config.Default()
	cfg.Home = "["
	env := &module.Env{Config: cfg, Stdout: io.Discard, Stderr: io.Discard}
	if err := edgesCmd(context.Background(), env, nil); err == nil {
		t.Fatal("edges command ignored its invalid state path")
	}
}
