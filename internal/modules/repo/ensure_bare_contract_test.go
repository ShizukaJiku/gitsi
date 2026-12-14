package repo

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/bridge"
	"github.com/ShizukaJiku/gitsi/internal/hubop"
)

func TestHubEnsureBareValidatesCreatesAndReportsBranches(t *testing.T) {
	t.Setenv("USERNAME", "")
	repos := t.TempDir()
	env, _ := newEnv(repos)
	call := func(name, branch string) (any, error) {
		t.Helper()
		b, err := json.Marshal(bridge.EnsureArgs{Name: name, Branch: branch})
		if err != nil {
			t.Fatal(err)
		}
		return hubEnsureBare(context.Background(), env, b, nil)
	}
	if _, err := call("../unsafe", "main"); err == nil {
		t.Fatal("unsafe repository name accepted")
	} else {
		var hop *hubop.Error
		if !errors.As(err, &hop) || hop.Code != hubop.CodeInvalid {
			t.Fatalf("invalid name error = %T %v", err, err)
		}
	}
	created, err := call("demo", "main")
	if err != nil || !created.(bridge.EnsureResult).Created {
		t.Fatalf("create bare = %#v, %v", created, err)
	}
	work := filepath.Join(t.TempDir(), "work")
	gitCmd(t, t.TempDir(), "init", "-q", "-b", "main", work)
	if err := os.WriteFile(filepath.Join(work, "file"), []byte("body"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitCmd(t, work, "add", "file")
	gitCmd(t, work, "-c", "user.name=test", "-c", "user.email=test@example.invalid", "commit", "-qm", "init")
	gitCmd(t, work, "push", "-q", filepath.Join(repos, "demo.git"), "main")
	reused, err := call("demo", "main")
	if err != nil {
		t.Fatal(err)
	}
	got := reused.(bridge.EnsureResult)
	if got.Created || len(got.Branches) != 1 || got.Branches[0] != "main" {
		t.Fatalf("existing bare result = %+v", got)
	}
}
