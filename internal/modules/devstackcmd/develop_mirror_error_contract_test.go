package devstackcmd

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/hubop"
	"github.com/ShizukaJiku/gitsi/internal/module"
)

func TestDevelopResolveReportsUnavailableMirrorBranch(t *testing.T) {
	root := t.TempDir()
	work := filepath.Join(root, "projects", "shop")
	snapshot := filepath.Join(work, "snapshot")
	if err := os.MkdirAll(snapshot, 0o700); err != nil {
		t.Fatal(err)
	}
	state := `{"effective":"snapshot","applied":{"environment":"dev","components":[{"name":"api","kind":"service","repository":"orders"}]}}`
	if err := os.WriteFile(filepath.Join(work, "state.json"), []byte(state), 0o600); err != nil {
		t.Fatal(err)
	}
	baseline := `{"Manifest":{"repositories":{"orders":{"branch":"main"}}}}`
	if err := os.WriteFile(filepath.Join(snapshot, ".build-sources.json"), []byte(baseline), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GITSI_DEVSTACK_HOME", filepath.Join(root, "projects"))
	cfg := config.Default()
	cfg.Role, cfg.Home, cfg.ReposDir = config.RoleHub, root, filepath.Join(root, "repos")
	raw, err := json.Marshal(debugArgs{Resolve: true, Repos: []string{"orders"}, Edge: "dev@laptop"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = developOp(t.Context(), &module.Env{Config: cfg}, raw, func(hubop.Event) {})
	if err == nil || !strings.Contains(err.Error(), "mirror branch main is unavailable") {
		t.Fatalf("develop resolve without a mirror branch = %v", err)
	}
}
