package providercmd

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/module"
)

// What the edge will run is changed by add and rm: both are recorded, without the arguments, which may hold a secret.
func TestAddAndRemoveAreAudited(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("USERPROFILE", dir)
	cfg := config.Default()
	cfg.Role = config.RoleEdge
	env := &module.Env{Config: cfg, Stdout: io.Discard, Stderr: io.Discard}
	if err := add(context.Background(), env, []string{"vault", "--", "vault", "read", "secret-path"}); err != nil {
		t.Fatal(err)
	}
	if err := rm(context.Background(), env, []string{"vault"}); err != nil {
		t.Fatal(err)
	}
	log, err := os.ReadFile(filepath.Join(dir, ".gitsi", "audit.log"))
	if err != nil || !strings.Contains(string(log), "provider.add\tvault runs vault\n") || !strings.Contains(string(log), "provider.rm\tvault\n") ||
		strings.Contains(string(log), "secret-path") {
		t.Fatalf("%q %v", log, err)
	}
}
