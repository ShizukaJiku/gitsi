package watchcmd

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/watch"
)

// fakeSelf records the calls to gitsi itself and answers whatever it is told.
type fakeSelf struct {
	calls [][]string
	fail  map[string]bool // first argument -> fails
}

func (f *fakeSelf) run(_ context.Context, args ...string) (string, error) {
	f.calls = append(f.calls, args)
	if f.fail[args[0]] {
		return "error: an antivirus removed the file", errors.New("exit 1")
	}
	return "Updated. SHA256 abc", nil
}

func newReactor(cfg config.Watch, f *fakeSelf) (*reactor, *bytes.Buffer) {
	var out bytes.Buffer
	return &reactor{cfg: cfg, self: f.run, out: &out, edge: "u@WORKSTATION", now: func() time.Time { return time.Date(2026, 11, 18, 22, 0, 0, 0, time.UTC) }}, &out
}

var upd = watch.Event{Type: watch.EvUpdate, Version: "0.12.0", SHA256: strings.Repeat("a", 64)}
var item = watch.Event{Type: watch.EvOutbox, ID: "1111111111111111", Kind: "file", Name: "a.zip"}

func TestNothingHappensWithoutReactions(t *testing.T) {
	f := &fakeSelf{}
	r, _ := newReactor(config.Watch{}, f)
	if r.react(context.Background(), upd) || r.react(context.Background(), item) || len(f.calls) != 0 || len(r.names()) != 0 {
		t.Fatalf("by default it only notifies: %v", f.calls)
	}
}

func TestAutoUpdateInstallsReportsAndAsksToRestart(t *testing.T) {
	f := &fakeSelf{}
	r, out := newReactor(config.Watch{AutoUpdate: true, Report: true}, f)
	if !r.react(context.Background(), upd) {
		t.Fatal("with the new version installed, watch must restart")
	}
	if len(f.calls) != 2 || f.calls[0][0] != "update" || f.calls[1][0] != "send" {
		t.Fatalf("update and then the report: %v", f.calls)
	}
	send := f.calls[1]
	if send[1] != "-to" || send[2] != "hub" || send[5] != "-name" || send[6] != "watch-update.txt" || !strings.Contains(send[4], "install version 0.12.0: OK") || !strings.Contains(send[4], "u@WORKSTATION") {
		t.Fatalf("report: %q", send)
	}
	if !strings.Contains(out.String(), "restarting watch") {
		t.Fatal(out.String())
	}
	if got := strings.Join(r.names(), ","); got != "update,report" {
		t.Fatal(got)
	}
}

func TestFailedUpdateDoesNotRestartAndIsReported(t *testing.T) {
	f := &fakeSelf{fail: map[string]bool{"update": true}}
	r, out := newReactor(config.Watch{AutoUpdate: true, Report: true}, f)
	if r.react(context.Background(), upd) {
		t.Fatal("when it fails there is no restart")
	}
	if !strings.Contains(f.calls[1][4], "FAILED") || !strings.Contains(out.String(), "this version is not retried") {
		t.Fatalf("%v %s", f.calls, out)
	}
}

func TestAutoTakeBringsNewItemsWithoutReportUnlessAsked(t *testing.T) {
	f := &fakeSelf{}
	r, out := newReactor(config.Watch{AutoTake: `C:\Users\u\Downloads\gitsi`}, f)
	if r.react(context.Background(), item) {
		t.Fatal("receiving something does not restart")
	}
	if len(f.calls) != 1 || strings.Join(f.calls[0], " ") != `take 1111111111111111 -dir C:\Users\u\Downloads\gitsi` {
		t.Fatalf("%v", f.calls)
	}
	if !strings.Contains(out.String(), "received a.zip") {
		t.Fatal(out.String())
	}
}

func TestNoticesAreShownOnlyWhenNotifyIsOn(t *testing.T) {
	done := watch.Event{Type: watch.EvDevstack, Name: "shop/orders-api"}
	failed := watch.Event{Type: watch.EvDevstackFailed, Name: "shop/orders-api", Detail: "build failed"}
	r, _ := newReactor(config.Watch{}, &fakeSelf{})
	var shown []string
	r.notify = func(title, msg string) { shown = append(shown, title+": "+msg) }
	on := false
	r.liveNotify = func() bool { return on }
	r.react(context.Background(), done)
	if len(shown) != 0 {
		t.Fatalf("off by default: %v", shown)
	}
	on = true
	r.react(context.Background(), done)
	r.react(context.Background(), failed)
	r.react(context.Background(), watch.Event{Type: watch.EvProxyLost})
	if len(shown) != 3 || !strings.Contains(shown[0], "shop/orders-api is deployed") || !strings.Contains(shown[1], "build failed") || !strings.Contains(shown[2], "build proxy") {
		t.Fatalf("notifications: %v", shown)
	}
	if got := (&reactor{cfg: config.Watch{Notify: true}}).names(); len(got) != 1 || got[0] != "notify" {
		t.Fatalf("names: %v", got)
	}
}

func TestWatchBinaryNoticesAReplacedExecutable(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gitsi.exe")
	if err := os.WriteFile(path, []byte("old binary"), 0o700); err != nil {
		t.Fatal(err)
	}
	changed := make(chan struct{}, 2)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go runWatchBinary(ctx, path, 5*time.Millisecond, func() { changed <- struct{}{} })
	time.Sleep(40 * time.Millisecond)
	select {
	case <-changed:
		t.Fatal("an untouched executable is not a change")
	default:
	}
	// same size and a newer time but the same bytes: not a change either
	later := time.Now().Add(time.Hour)
	if err := os.Chtimes(path, later, later); err != nil {
		t.Fatal(err)
	}
	time.Sleep(40 * time.Millisecond)
	select {
	case <-changed:
		t.Fatal("the same content is not a change")
	default:
	}
	if err := os.WriteFile(path, []byte("new binary!"), 0o700); err != nil {
		t.Fatal(err)
	}
	select {
	case <-changed:
	case <-time.After(2 * time.Second):
		t.Fatal("a replaced executable must be noticed")
	}
}
