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

func TestDevelopOpRejectsMalformedJSONBeforeProjectLookup(t *testing.T) {
	cfg := config.Default()
	cfg.Role = config.RoleHub
	_, err := developOp(t.Context(), &module.Env{Config: cfg}, []byte(`{"action":`), func(hubop.Event) {})
	if err == nil || !strings.Contains(err.Error(), "invalid arguments") {
		t.Fatalf("malformed debug request = %v", err)
	}
}

func TestDevelopOpReturnsAppliedProjectStateReadFailure(t *testing.T) {
	root := t.TempDir()
	project := filepath.Join(root, "shop")
	if err := os.MkdirAll(project, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(project, "state.json"), []byte("not-json"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GITSI_DEVSTACK_HOME", root)
	cfg := config.Default()
	cfg.Role = config.RoleHub
	args := debugArgs{Repos: []string{"orders"}, Edge: "dev@laptop", Base: strings.Repeat("a", 40)}
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	_, err = developOp(t.Context(), &module.Env{Config: cfg}, raw, func(hubop.Event) {})
	if err == nil || !strings.Contains(err.Error(), "read project state") {
		t.Fatalf("invalid applied project state = %v", err)
	}
}
