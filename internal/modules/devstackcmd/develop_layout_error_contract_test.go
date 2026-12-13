package devstackcmd

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/devstack"
	"github.com/ShizukaJiku/gitsi/internal/hubop"
	"github.com/ShizukaJiku/gitsi/internal/layout"
	"github.com/ShizukaJiku/gitsi/internal/module"
)

func TestDevelopOpReturnsHubLayoutErrorAfterMatchingAppliedService(t *testing.T) {
	root := t.TempDir()
	t.Setenv("GITSI_DEVSTACK_HOME", root)
	work := filepath.Join(root, "shop")
	if err := os.MkdirAll(work, 0o700); err != nil {
		t.Fatal(err)
	}
	state, err := json.Marshal(devstack.State{Applied: &devstack.Plan{
		Environment: "dev",
		Components:  []devstack.Planned{{Name: "api", Kind: "service", Repo: "orders"}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(work, "state.json"), state, 0o600); err != nil {
		t.Fatal(err)
	}
	want := errors.New("hub layout unavailable")
	cfg := config.Default()
	cfg.Role = config.RoleEdge
	env := &module.Env{Config: cfg, LayoutFn: func(_ context.Context) (layout.Layout, error) { return layout.Layout{}, want }}
	raw, err := json.Marshal(debugArgs{Resolve: true, Repos: []string{"orders"}, Edge: "dev@laptop"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := developOp(t.Context(), env, raw, func(hubop.Event) {}); !errors.Is(err, want) {
		t.Fatalf("develop with a failing hub layout = %v", err)
	}
}
