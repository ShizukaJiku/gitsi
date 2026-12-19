package provision

import (
	"context"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/config"
)

// The registration scripts are PowerShell: a Unix hub is refused before anything is created, saying what to do.
func TestRotateKeyRefusesAUnixHub(t *testing.T) {
	cfg := config.Default()
	cfg.Hub.Host, cfg.Hub.User, cfg.Hub.KeyFile, cfg.Hub.OS = "192.0.2.1", "user", "/home/user/.ssh/id_ed25519", "linux"
	_, err := RotateKey(context.Background(), KeyDeps{}, cfg, KeyOptions{SSHDir: t.TempDir()})
	if err == nil || !strings.Contains(err.Error(), "authorized_keys") {
		t.Fatalf("%v", err)
	}
}
