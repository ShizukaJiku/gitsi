package mirrorcmd

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/config"
)

func TestSyncRejectsInvalidConfigurationAndUnknownSelection(t *testing.T) {
	r := newRig(t)
	r.env.Config.Mirror = config.Mirror{Repos: []config.MirrorRepo{{Name: "bad name", URL: "https://origin.test/bad.git", Branches: []string{"main"}}}}
	persist(t, r.env.Config)
	if err := syncCmd(context.Background(), r.env, nil); err == nil || !strings.Contains(err.Error(), "invalid mirror repo") {
		t.Fatalf("invalid mirror config = %v", err)
	}
	r.env.Config.Mirror = config.Mirror{Repos: []config.MirrorRepo{{Name: "app", URL: "https://origin.test/app.git", Branches: []string{"main"}}}}
	persist(t, r.env.Config)
	if err := syncCmd(context.Background(), r.env, []string{"missing"}); err == nil || !strings.Contains(err.Error(), "not mirrored") {
		t.Fatalf("unknown selection = %v", err)
	}
}

func TestLoadStateTreatsCorruptJSONAsEmpty(t *testing.T) {
	t.Setenv("USERPROFILE", t.TempDir())
	t.Setenv("HOME", t.TempDir())
	p, err := statePath()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := loadState(); len(got) != 0 {
		t.Fatalf("corrupt state = %#v", got)
	}
}
