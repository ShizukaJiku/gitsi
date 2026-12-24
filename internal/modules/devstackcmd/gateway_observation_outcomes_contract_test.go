package devstackcmd

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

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
	gone := gateway.DevstackListenerName("shop", "gone-db")
	absent := gateway.DevstackListenerName("shop", "absent-db")
	since := time.Now().Add(-time.Hour).UTC()
	last := time.Now().Add(-2 * time.Hour).UTC()
	listeners, err := json.Marshal(map[string]any{
		ready:  map[string]any{"edge_ready": true, "edge": "laptop", "since": since},
		gone:   map[string]any{"edge_ready": false, "edge": "laptop", "last_served": last},
		absent: map[string]any{"edge_ready": false, "edge": "laptop"},
	})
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
		{Name: "gone-db", Kind: "remote"},
		{Name: "absent-db", Kind: "remote"},
		{Name: "api", Kind: "service"},
	}}}
	got, _ := observeGateway(t.Context(), e, state)
	// status, doctor and routes all show these lines: which edge serves each destination and since when, or until when (#56)
	want := map[string]string{
		"ready-db":   "served by laptop since " + when(since, time.Now()),
		"gone-db":    "no edge serves it; laptop served it until " + when(last, time.Now()),
		"absent-db":  "no edge serves it (expected from laptop)",
		"missing-db": "no edge serves it (expected from an edge)",
	}
	for name, line := range want {
		if got[name] != line {
			t.Errorf("%s = %q, want %q", name, got[name], line)
		}
	}
	if _, included := got["api"]; included || len(got) != 4 {
		t.Fatalf("non-remote component appeared in gateway status: %v", got)
	}
}
