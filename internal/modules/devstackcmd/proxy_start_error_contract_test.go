package devstackcmd

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/fault"
	"github.com/ShizukaJiku/gitsi/internal/gateway"
	"github.com/ShizukaJiku/gitsi/internal/hub"
	"github.com/ShizukaJiku/gitsi/internal/module"
	"github.com/ShizukaJiku/gitsi/internal/transport"
)

func TestProxyReportsHubWithoutBuildProxyCapability(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("USERPROFILE", dir)
	t.Setenv("GITSI_GATEWAY_DIR", dir)
	state := `{"current_revision":1,"history":{"1":{"targets":{"mirror":{"address":"repo.test:443","consumer":"build"}}}},"trusted_edges":{}}`
	if err := os.WriteFile(filepath.Join(dir, "state.json"), []byte(state), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.Policy.AllowGateway = true
	tr := proxySessionTransport{hubFake: &hubFake{}, config: hub.Config{Agent: "proxy-test", Handler: proxyTestHandler(dir)}, result: make(chan error, 1)}
	env := &module.Env{Config: cfg, Transport: tr}
	err := proxy(t.Context(), env, nil)
	if err == nil || !strings.Contains(err.Error(), "hub has no build proxy") {
		t.Fatalf("proxy without the hub capability = %v", err)
	}
	select {
	case <-tr.result:
	case <-time.After(3 * time.Second):
		t.Fatal("proxy handshake did not close")
	}
}

// The build proxy offers itself again when its session with the hub ends, until the policy is turned off.
func TestProxyReconnects(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("USERPROFILE", dir)
	t.Setenv("GITSI_GATEWAY_DIR", dir)
	state := `{"current_revision":1,"history":{"1":{"targets":{"mirror":{"address":"repo.test:443","consumer":"build"}}}},"trusted_edges":{}}`
	if err := os.WriteFile(filepath.Join(dir, "state.json"), []byte(state), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	if err := cfg.Update(func(c *config.Config) error { c.Policy.AllowGateway, c.Policy.Audit = true, false; return nil }); err != nil {
		t.Fatal(err)
	}
	old := proxyRetry
	proxyRetry = time.Millisecond
	t.Cleanup(func() { proxyRetry = old })
	base := proxySessionTransport{hubFake: &hubFake{}, result: make(chan error, 8),
		config: hub.Config{Agent: "proxy-test", Caps: []string{gateway.ProxyCapability}, Handler: proxyTestHandler(dir)}}
	tr := &droppingTransport{proxySessionTransport: base, streams: make(chan transport.Stream, 8)}
	env, _, _ := edgeEnv(tr.hubFake)
	env.Config, env.Transport = cfg, tr
	out := make(chanWriter, 64)
	env.Stdout = out
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- proxy(ctx, env, nil) }()
	out.wait(t, "Build proxy open as")
	(<-tr.streams).Close() // the network drops
	out.wait(t, "Build proxy open again")
	if err := cfg.Update(func(c *config.Config) error { c.Policy.AllowGateway = false; return nil }); err != nil {
		t.Fatal(err)
	}
	env.Config.Policy.AllowGateway = true // what the command started with
	(<-tr.streams).Close()
	select {
	case err := <-done:
		if fe, ok := fault.As(err); !ok || fe.Kind != fault.FeatureOff {
			t.Fatalf("turning the gateway off ends the proxy: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("it did not end with the policy off")
	}
}

// droppingTransport hands the test the streams it opens, so it can cut them.
type droppingTransport struct {
	proxySessionTransport
	streams chan transport.Stream
}

func (d *droppingTransport) Stream(ctx context.Context, command string) (transport.Stream, error) {
	s, err := d.proxySessionTransport.Stream(ctx, command)
	if err == nil {
		d.streams <- s
	}
	return s, err
}

type chanWriter chan string

func (c chanWriter) Write(p []byte) (int, error) { c <- string(p); return len(p), nil }

func (c chanWriter) wait(t *testing.T, want string) {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		select {
		case line := <-c:
			if strings.Contains(line, want) {
				return
			}
		case <-deadline:
			t.Fatalf("no %q", want)
		}
	}
}
