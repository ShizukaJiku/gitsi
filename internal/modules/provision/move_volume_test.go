package provision

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/fsx"
)

// A destination can be on another drive than the hub's home (the gateway's folder, the devstack root): a rename does not cross.
func TestMoveFileCrossesVolumes(t *testing.T) {
	old := rename
	defer func() { rename = old }()
	calls := 0
	rename = func(from, to string) error {
		if calls++; calls == 1 {
			return &os.LinkError{Op: "rename", Old: from, New: to, Err: errors.New("not the same device")}
		}
		return fsx.RenameRetry(from, to)
	}
	src, dst := filepath.Join(t.TempDir(), "from"), filepath.Join(t.TempDir(), "to")
	if err := os.WriteFile(src, []byte("private"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := moveFile(src, dst); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(dst); err != nil || string(got) != "private" {
		t.Fatalf("%q %v", got, err)
	}
	if _, err := os.Stat(src); !os.IsNotExist(err) {
		t.Fatal("the source stayed")
	}
	left, _ := os.ReadDir(filepath.Dir(dst))
	if len(left) != 1 || strings.Contains(left[0].Name(), ".move") {
		t.Fatalf("temporaries are left: %v", left)
	}
}
