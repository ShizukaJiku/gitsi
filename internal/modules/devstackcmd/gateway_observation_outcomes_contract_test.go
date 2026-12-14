package devstackcmd

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/devstack"
	"github.com/ShizukaJiku/gitsi/internal/gateway"
)

func TestObserveGatewayReportsReadyAndMissingListenerPerRemote(t *testing.T) {
	source := t.TempDir()
	manifest := `{"x-devstack":{"version":1,"project":"shop","mode":"hub","environments":{"dev":{}},"compose":{"g":{"files":["compose.yml"]}},"components":{"proxy":{"kind":"infra","group":"g","service":"proxy"},"ready":{"kind":"virtual"}},"selections":{"default":["ready"]},"routing":{"proxy":"proxy","gateway":"gateway"}}}`
	if err := os.WriteFile(filepath.Join(source, "devstack.yml"), []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, "compose.yml"), []byte("services: {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ready := gateway.DevstackListenerName("shop", "ready-db")
	listeners, err := json.Marshal(map[string]any{ready: map[string]bool{"edge_ready": true}})
	if err != nil {
		t.Fatal(err)
	}
	e := devstack.Engine{
		Source: source,
		Run: func(_ context.Context, _ string, _ map[string]string, _ io.Reader, _ ...string) ([]byte, error) {
			return listeners, nil
		},
	}
	t.Setenv("GITSI_GATEWAY_DIR", t.TempDir())
	state := devstack.State{Source: source, Applied: &devstack.Plan{Project: "shop", Components: []devstack.Planned{
		{Name: "ready-db", Kind: "remote"},
		{Name: "missing-db", Kind: "remote"},
		{Name: "api", Kind: "service"},
	}}}
	got := observeGateway(t.Context(), e, state)
	if got["ready-db"] != "edge target available" || got["missing-db"] != "edge disconnected or target revision unavailable" {
		t.Fatalf("gateway outcomes = %v", got)
	}
	if _, included := got["api"]; included || len(got) != 2 {
		t.Fatalf("non-remote component appeared in gateway status: %v", got)
	}
}
