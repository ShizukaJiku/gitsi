package devstackcmd

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/layout"
	"github.com/ShizukaJiku/gitsi/internal/module"
)

func TestPrepareDockerRejectsMissingFetcherAndLayoutFailure(t *testing.T) {
	t.Run("transport cannot fetch", func(t *testing.T) {
		cfg := config.Default()
		cfg.Policy.AllowExec = true
		env := &module.Env{Config: cfg}
		if _, _, err := prepareDocker(t.Context(), env); err == nil || !strings.Contains(err.Error(), "cannot download") {
			t.Fatalf("prepareDocker without Fetcher = %v", err)
		}
	})

	t.Run("hub layout error", func(t *testing.T) {
		cfg := config.Default()
		cfg.Policy.AllowExec = true
		want := errors.New("hub layout unavailable")
		env := &module.Env{
			Config:    cfg,
			Transport: &clientHub{},
			LayoutFn:  func(context.Context) (layout.Layout, error) { return layout.Layout{}, want },
		}
		if _, _, err := prepareDocker(t.Context(), env); !errors.Is(err, want) {
			t.Fatalf("prepareDocker layout error = %v", err)
		}
	})
}

func TestRepoContextReadsLocalAndRemoteRepositoryAliases(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
		}
	}
	runGit("init", "-q")
	runGit("config", "--local", "gitsi.devstackRepo", "customer-catalog")
	runGit("remote", "add", "origin", "https://example.invalid/team/Storefront.git")
	runGit("remote", "add", "mirror", "ssh://git@example.invalid/team/SharedLib.git")

	root, repos, err := repoContext(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	gotInfo, err := os.Stat(root)
	if err != nil {
		t.Fatal(err)
	}
	wantInfo, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(gotInfo, wantInfo) {
		t.Fatalf("repository root = %q, want same directory as %q", root, dir)
	}
	for _, name := range []string{strings.ToLower(filepath.Base(dir)), "customer-catalog", "storefront", "sharedlib"} {
		if !repos[name] {
			t.Errorf("repository alias %q missing from %v", name, repos)
		}
	}
}

func TestRepoContextRejectsDirectoryOutsideGitRepository(t *testing.T) {
	t.Chdir(t.TempDir())
	if _, _, err := repoContext(t.Context()); err == nil || err.Error() != "run from the service repository" {
		t.Fatalf("repoContext outside git = %v", err)
	}
}

func TestRepoContextIgnoresInvalidLocalAlias(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	for _, args := range [][]string{{"init", "-q"}, {"config", "--local", "gitsi.devstackRepo", "bad/name"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
		}
	}
	_, repos, err := repoContext(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if repos["bad/name"] {
		t.Fatalf("invalid alias was accepted: %v", repos)
	}
	if _, ok := repos[strings.ToLower(filepath.Base(dir))]; !ok {
		t.Fatalf("directory name alias missing: %v", repos)
	}
}
