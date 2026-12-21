package watchcmd

import (
	"context"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/desktop"
	"github.com/ShizukaJiku/gitsi/internal/hub"
	"github.com/ShizukaJiku/gitsi/internal/module"
	"github.com/ShizukaJiku/gitsi/internal/proto"
	"github.com/ShizukaJiku/gitsi/internal/transport"
	"github.com/ShizukaJiku/gitsi/internal/watch"
)

type liveWatchTransport struct{}

func (liveWatchTransport) Run(context.Context, string) (transport.Result, error) {
	return transport.Result{}, nil
}
func (liveWatchTransport) Forward(context.Context, []transport.Forward) (transport.Tunnel, error) {
	return nil, io.EOF
}
func (liveWatchTransport) Stream(ctx context.Context, _ string) (transport.Stream, error) {
	client, server := net.Pipe()
	go func() {
		defer server.Close()
		_ = hub.Serve(ctx, proto.NewArmorReader(server), proto.NewArmorWriter(server), hub.Config{
			Agent: "test-hub", Caps: []string{watch.Cap}, Handler: liveWatchHandler{},
		})
	}()
	return client, nil
}

type liveWatchHandler struct{}

func (liveWatchHandler) Handle(_ context.Context, f proto.Frame, w io.Writer) error {
	if f.Kind != proto.KindWatch {
		return io.EOF
	}
	return proto.WriteJSON(w, proto.KindEvent, watch.Event{Type: watch.EvHello, Version: "test"})
}

func TestRunEdgeCompletesNegotiationAndReceivesHello(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	cfg := config.Default()
	cfg.Policy.Audit = false
	out := &syncBuffer{}
	env := &module.Env{Stdout: out, Stderr: io.Discard, Config: cfg, Transport: liveWatchTransport{}}
	s, err := newSession(env, false)
	if err != nil {
		t.Fatal(err)
	}
	// stop once the hub's hello arrived, not after a fixed time: a slow machine took longer than 100 ms to get there
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- s.runEdge(ctx) }()
	for deadline := time.Now().Add(10 * time.Second); !strings.Contains(out.String(), "listening to the hub (gitsi test)") && time.Now().Before(deadline); {
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	err = <-done
	s.close()
	if err != nil {
		t.Fatalf("runEdge: %v", err)
	}
	if !strings.Contains(out.String(), "listening to the hub (gitsi test)") || !strings.Contains(out.String(), "watch stopped") {
		t.Fatalf("successful watch session output = %q", out.String())
	}
}

func TestRunEdgeReportsMissingClipboardCapability(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	cfg := config.Default()
	cfg.Policy.Audit = false
	cfg.Policy.AllowClip = true
	out := &syncBuffer{}
	env := &module.Env{Stdout: out, Stderr: io.Discard, Config: cfg, Transport: liveWatchTransport{}}
	fake := &fakeUI{done: make(chan struct{})}
	oldStartUI := startUI
	startUI = func(desktop.Options) (ui, error, error) { return fake, nil, nil }
	t.Cleanup(func() { startUI = oldStartUI })
	s, err := newSession(env, false)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- s.runEdge(ctx) }()
	for deadline := time.Now().Add(10 * time.Second); !strings.Contains(out.String(), "does not offer the shared clipboard") && time.Now().Before(deadline); {
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("runEdge: %v", err)
	}
	s.close()
	if !strings.Contains(out.String(), "does not offer the shared clipboard") {
		t.Fatalf("missing clipboard capability warning in %q", out.String())
	}
}
