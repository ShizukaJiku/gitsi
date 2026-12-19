package provision

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/config"
)

// A file that cannot be read is not an empty file: rewriting it would leave only gitsi's part.
func TestAnUnreadableSSHFileIsLeftAlone(t *testing.T) {
	old := readOwn
	readOwn = func(string) ([]byte, error) { return nil, fs.ErrPermission }
	defer func() { readOwn = old }()
	dir := t.TempDir()
	cfg := config.Default()
	cfg.Hub.Host, cfg.Hub.User, cfg.Hub.KeyFile = "192.0.2.1", "u", "k"
	for name, write := range map[string]func() error{
		"config":      func() error { return writeSSHConfig(dir, cfg) },
		"known_hosts": func() error { return PinKnownHosts(filepath.Join(dir, "known_hosts"), "192.0.2.1 ssh-ed25519 AAAA") },
	} {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte("mine\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := write(); !errors.Is(err, fs.ErrPermission) {
			t.Errorf("%s: %v", name, err)
		}
		if got, _ := os.ReadFile(path); string(got) != "mine\n" {
			t.Errorf("%s was rewritten: %q", name, got)
		}
	}
}
