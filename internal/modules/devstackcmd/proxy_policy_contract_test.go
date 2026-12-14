package devstackcmd

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/module"
)

func TestProxyRefusesBuildTargetsWhenGatewayPolicyIsDisabled(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("GITSI_GATEWAY_DIR", dir)
	state := `{"current_revision":1,"history":{"1":{"targets":{"mirror":{"address":"repo.test:443","consumer":"build"}}}},"trusted_edges":{}}`
	if err := os.WriteFile(filepath.Join(dir, "state.json"), []byte(state), 0o600); err != nil {
		t.Fatal(err)
	}
	var stderr strings.Builder
	env := &module.Env{Config: config.Default(), Stderr: &stderr}
	err := proxy(context.Background(), env, nil)
	if err == nil || !strings.Contains(err.Error(), "policy is off") {
		t.Fatalf("proxy with gateway policy disabled = %v", err)
	}
	if !strings.Contains(stderr.String(), "not offered to the hub") {
		t.Fatalf("policy reason was not reported to stderr: %q", stderr.String())
	}
}
