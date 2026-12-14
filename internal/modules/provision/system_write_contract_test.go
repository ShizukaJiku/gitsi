package provision

import (
	"os"
	"path/filepath"
	"testing"
)

func TestRealSystemWriteFileCreatesParentsAndPropagatesErrors(t *testing.T) {
	root := t.TempDir()
	dest := filepath.Join(root, "nested", "sshd_config")
	if err := (realSystem{}).WriteFile(dest, []byte("Port 22\n")); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	if data, err := os.ReadFile(dest); err != nil || string(data) != "Port 22\n" {
		t.Fatalf("written file = %q, %v", data, err)
	}
	blocker := filepath.Join(root, "not-a-directory")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := (realSystem{}).WriteFile(filepath.Join(blocker, "child"), []byte("x")); err == nil {
		t.Fatal("WriteFile must report when its parent cannot be created")
	}
	dir := filepath.Join(root, "directory")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := (realSystem{}).WriteFile(dir, []byte("x")); err == nil {
		t.Fatal("WriteFile must report when the destination is a directory")
	}
}
