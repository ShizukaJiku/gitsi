package mirrorcmd

import (
	"os"
	"path/filepath"
	"testing"
)

func TestStateSaveCreatesDirectoryAndReportsFilesystemFailure(t *testing.T) {
	home := t.TempDir()
	t.Setenv("USERPROFILE", home)
	t.Setenv("HOME", home)
	if err := (state{"app": {"main": {Tip: "abc"}}}).save(); err != nil {
		t.Fatalf("save state: %v", err)
	}
	p := filepath.Join(home, ".gitsi", "mirror-state.json")
	if _, err := os.Stat(p); err != nil {
		t.Fatalf("state file missing: %v", err)
	}
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Dir(p)); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Dir(p), []byte("file"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := (state{}).save(); err == nil {
		t.Fatal("save succeeded when the state directory path is a file")
	}
}
