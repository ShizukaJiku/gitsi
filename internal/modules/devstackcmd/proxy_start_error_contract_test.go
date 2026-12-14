package devstackcmd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/hub"
	"github.com/ShizukaJiku/gitsi/internal/module"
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
