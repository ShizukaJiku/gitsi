package remote

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPrepareCloneReportsCloneAndFetchFailures(t *testing.T) {
	gitIdentity(t)
	root := t.TempDir()
	work := filepath.Join(root, "clone after bad source")
	badBridge := filepath.Join(root, "not a repository")
	if err := prepareClone(context.Background(), filepath.ToSlash(badBridge), filepath.ToSlash(work), ""); err == nil || !strings.Contains(err.Error(), "prepare") {
		t.Fatalf("clone failure = %v", err)
	}

	bridge := filepath.Join(root, "bridge without run ref")
	if err := os.MkdirAll(bridge, 0o700); err != nil {
		t.Fatal(err)
	}
	git(t, root, "init", "-q", bridge)
	write(t, filepath.Join(bridge, "source.txt"), "committed")
	git(t, bridge, "add", ".")
	git(t, bridge, "commit", "-qm", "initial")
	err := prepareClone(context.Background(), filepath.ToSlash(bridge), filepath.ToSlash(filepath.Join(root, "clone missing ref")), "")
	if err == nil || !strings.Contains(err.Error(), "couldn't find remote ref") {
		t.Fatalf("fetch failure = %v", err)
	}
}
