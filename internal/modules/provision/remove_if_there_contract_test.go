package provision

import (
	"os"
	"path/filepath"
	"testing"
)

func TestRemoveIfThereHandlesMissingExistingAndBlockedPaths(t *testing.T) {
	dir := t.TempDir()
	if err := removeIfThere(filepath.Join(dir, "missing")); err != nil {
		t.Fatalf("missing path: %v", err)
	}
	file := filepath.Join(dir, "created")
	if err := os.WriteFile(file, []byte("gitsi"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := removeIfThere(file); err != nil {
		t.Fatalf("existing file: %v", err)
	}
	if _, err := os.Stat(file); !os.IsNotExist(err) {
		t.Fatalf("file remains after removal: %v", err)
	}
	blocked := filepath.Join(dir, "nonempty")
	if err := os.Mkdir(blocked, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(blocked, "keep"), []byte("user data"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := removeIfThere(blocked); err == nil {
		t.Fatal("nonempty directory must report the remove error")
	}
}
