package repo

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/gitx"
	"github.com/ShizukaJiku/gitsi/internal/workdirs"
)

func TestRememberRecordsValidRemoteAndIgnoresMissingOrInvalidRemote(t *testing.T) {
	home := t.TempDir()
	t.Setenv("USERPROFILE", home)
	t.Setenv("HOME", home)
	root := filepath.Join(t.TempDir(), "work")
	gitCmd(t, t.TempDir(), "init", "-q", root)
	g := gitx.New(root)
	remember(context.Background(), g, root, "missing")
	if entries, err := workdirs.List(); err != nil || len(entries) != 0 {
		t.Fatalf("missing remote recorded: %+v, %v", entries, err)
	}
	gitCmd(t, root, "config", "remote.origin.url", "https://example.invalid/.git")
	remember(context.Background(), g, root, "origin")
	if entries, err := workdirs.List(); err != nil || len(entries) != 0 {
		t.Fatalf("empty derived repo name recorded: %+v, %v", entries, err)
	}
	gitCmd(t, root, "config", "remote.origin.url", "https://example.invalid/sample.git")
	remember(context.Background(), g, root, "origin")
	entries, err := workdirs.List()
	if err != nil || len(entries) != 1 {
		t.Fatalf("valid remote workdir = %+v, %v", entries, err)
	}
	if entries[0].Repo != "sample" || filepath.Clean(entries[0].Path) != filepath.Clean(root) {
		t.Fatalf("remembered entry = %+v", entries[0])
	}
}
