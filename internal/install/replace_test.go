package install

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func write(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o700); err != nil {
		t.Fatal(err)
	}
}

// A process started before an earlier update keeps <exe>.old locked. A folder with content stands in for it: like a running
// executable, it can be neither removed nor replaced.
func TestReplaceWhileAnEarlierCopyIsStillInUse(t *testing.T) {
	dir := t.TempDir()
	self, next := filepath.Join(dir, "gitsi.exe"), filepath.Join(dir, "gitsi.exe.new")
	write(t, self, "current")
	write(t, next, "new")
	write(t, filepath.Join(self+".old", "locked"), "x")
	if err := Replace(self, next); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(self); err != nil || string(b) != "new" {
		t.Fatalf("%q %v", b, err)
	}
	if left, _ := filepath.Glob(self + ".old-*"); len(left) != 0 {
		t.Fatalf("a copy nobody uses must be removed: %v", left)
	}
}

func TestReplaceRestoresOnFailure(t *testing.T) {
	dir := t.TempDir()
	self := filepath.Join(dir, "gitsi.exe")
	write(t, self, "current")
	// the new one does not exist: the second rename fails and the first must be undone
	err := Replace(self, filepath.Join(dir, "missing.new"))
	if err == nil || !strings.Contains(err.Error(), "was restored") {
		t.Fatalf("%v", err)
	}
	if b, _ := os.ReadFile(self); string(b) != "current" {
		t.Fatalf("the executable should be restored: %q", b)
	}
	if left, _ := filepath.Glob(self + ".old*"); len(left) != 0 {
		t.Fatal("no .old may remain after restoring")
	}
}

// When the previous one cannot be brought back either, there is no executable where the user runs it: the error must not claim
// it was restored, and must say where the previous one is.
func TestReplaceSaysWhereThePreviousOneIsWhenRestoringFails(t *testing.T) {
	dir := t.TempDir()
	self, next := filepath.Join(dir, "gitsi.exe"), filepath.Join(dir, "gitsi.exe.new")
	write(t, self, "current")
	write(t, next, "new")
	calls, prev := 0, rename
	rename = func(src, dst string) error {
		calls++
		if calls == 1 {
			return os.Rename(src, dst) // moving the current one aside works
		}
		return errors.New("disk full")
	}
	t.Cleanup(func() { rename = prev })
	err := Replace(self, next)
	aside, _ := filepath.Glob(self + ".old-*")
	if err == nil || strings.Contains(err.Error(), "restored") || len(aside) != 1 || !strings.Contains(err.Error(), aside[0]) {
		t.Fatalf("%v (aside: %v)", err, aside)
	}
	if b, _ := os.ReadFile(aside[0]); string(b) != "current" {
		t.Fatalf("the previous executable must be intact where the error says: %q", b)
	}
}
