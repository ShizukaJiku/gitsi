package watchcmd

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/clip"
	"github.com/ShizukaJiku/gitsi/internal/clipboard"
	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/module"
)

type autostartResult struct {
	setErr, removeErr error
	command           string
}

func (a *autostartResult) Set(command string) error { a.command = command; return a.setErr }
func (a *autostartResult) Remove() error            { a.command = ""; return a.removeErr }
func (a *autostartResult) Get() (string, bool, error) {
	return a.command, a.command != "", nil
}

func TestAutostartCommandRoleActionsAndFailures(t *testing.T) {
	old := autostart
	a := &autostartResult{}
	autostart = a
	t.Cleanup(func() { autostart = old })
	env, _ := clipHubEnv(t, false)
	if err := autostartCmd(env, "on"); err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(a.command, `watch -tray`) || !strings.Contains(env.Stdout.(*syncBuffer).String(), "clip policy is off") {
		t.Fatalf("command/output = %q / %q", a.command, env.Stdout.(*syncBuffer).String())
	}
	a.setErr = errors.New("registry unavailable")
	if err := autostartCmd(env, "on"); err == nil || !strings.Contains(err.Error(), "could not add") {
		t.Fatalf("Set error = %v", err)
	}
	a.setErr = nil
	if err := autostartCmd(env, "off"); err != nil || !strings.Contains(env.Stdout.(*syncBuffer).String(), "no longer starts") {
		t.Fatalf("off = %v, output %q", err, env.Stdout.(*syncBuffer).String())
	}
	a.removeErr = errors.New("registry unavailable")
	if err := autostartCmd(env, "off"); err == nil || !strings.Contains(err.Error(), "could not remove") {
		t.Fatalf("Remove error = %v", err)
	}
	if err := autostartCmd(env, "maybe"); err == nil || !strings.Contains(err.Error(), "takes on or off") {
		t.Fatalf("invalid value = %v", err)
	}

	edge := config.Default()
	if err := autostartCmd(&module.Env{Config: edge}, "on"); err == nil || !strings.Contains(err.Error(), "for the hub") {
		t.Fatalf("edge accepted autostart: %v", err)
	}
}

func TestRefreshServicesRoleTrayAndInvalidRows(t *testing.T) {
	oldRun := runSelf
	t.Cleanup(func() { runSelf = oldRun })
	calls := 0
	runSelf = func(_ context.Context, _ string, args ...string) (string, string, error) {
		calls++
		if strings.Join(args, " ") == "--json svc ls" {
			return `[{"name":"postgres"},{"name":"bad/name"}]`, "", nil
		}
		return "", "", nil
	}
	cfg := config.Default()
	s := &session{env: &module.Env{Config: cfg}}
	s.refreshServices(context.Background()) // no tray
	cfg.Role = config.RoleHub
	s.tray = true
	s.refreshServices(context.Background()) // hub does not open service tunnels
	if calls != 0 {
		t.Fatalf("unneeded list calls = %d", calls)
	}
	cfg.Role = config.RoleEdge
	s.refreshServices(context.Background())
	rows, reason, at := s.services.get()
	if calls != 1 || reason != "" || at.IsZero() || len(rows) != 1 || rows[0].Name != "postgres" {
		t.Fatalf("services = %+v, %q, %v (calls %d)", rows, reason, at, calls)
	}
	runSelf = func(context.Context, string, ...string) (string, string, error) {
		return "", "could not connect", errors.New("exit status 1")
	}
	s.refreshServices(context.Background())
	_, reason, _ = s.services.get()
	if !strings.Contains(reason, "could not connect") {
		t.Fatalf("list failure reason = %q", reason)
	}
}

func TestServicesMenuEmptyAndFailureSnapshots(t *testing.T) {
	cfg := config.Default()
	cfg.Policy.AllowServices = true
	oldLoadConfig := loadConfig
	loadConfig = func() (*config.Config, error) { return cfg, nil }
	t.Cleanup(func() { loadConfig = oldLoadConfig })
	s := &session{env: &module.Env{Config: cfg}}
	if got := s.servicesMenu(context.Background()); !strings.Contains(got.Sub[0].Label, "Reading") {
		t.Fatalf("unread menu = %+v", got)
	}
	s.services.at = s.services.at.AddDate(0, 0, 1)
	s.services.err = "network failed"
	if got := s.servicesMenu(context.Background()); !strings.Contains(got.Sub[0].Label, "Could not read them: network failed") {
		t.Fatalf("failed menu = %+v", got)
	}
	s.services.err = ""
	s.services.val = []svcRow{}
	if got := s.servicesMenu(context.Background()); !strings.Contains(got.Sub[0].Label, "No services yet") {
		t.Fatalf("empty menu = %+v", got)
	}
}

func TestPollSlotReceivesNewEdgeCopyAndStopsOnContext(t *testing.T) {
	data := []byte("from edge")
	item := clip.Item{ID: clip.NewID(), Kind: clip.KindText, Size: int64(len(data)), SHA256: clip.Sum(data),
		Origin: "edge", Time: time.Now()}
	slot := &clip.Slot{Dir: t.TempDir()}
	if err := slot.Put(item, data); err != nil {
		t.Fatal(err)
	}
	received := make(chan string, 1)
	sh := &clip.Sharer{Write: func(_ context.Context, content clipboard.Content) error {
		received <- content.Text
		return nil
	}}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- pollSlot(ctx, slot, sh, time.Now().Add(-time.Second), time.Millisecond) }()
	select {
	case got := <-received:
		if got != string(data) {
			t.Fatalf("received clipboard = %q", got)
		}
	case <-time.After(time.Second):
		t.Fatal("new edge copy was not written")
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("poll did not stop with its context")
	}
}
