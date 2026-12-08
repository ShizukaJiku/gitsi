package update

import (
	"os"
	"path/filepath"
	"testing"
)

// A process started before an earlier update keeps <exe>.old locked. A folder with content stands in for it: like a running
// executable, it can be neither removed nor replaced.
func TestReplaceExeWhileAnEarlierCopyIsStillInUse(t *testing.T) {
	dir := t.TempDir()
	self, next := filepath.Join(dir, "gitsi.exe"), filepath.Join(dir, "gitsi.exe.new")
	for path, text := range map[string]string{self: "current", next: "new", filepath.Join(self+".old", "locked"): "x"} {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := replaceExe(self, next); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(self); err != nil || string(b) != "new" {
		t.Fatalf("%q %v", b, err)
	}
	if left, _ := filepath.Glob(self + ".old-*"); len(left) != 0 {
		t.Fatalf("a copy nobody uses must be removed: %v", left)
	}
}
