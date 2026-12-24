package repo

import (
	"context"
	"flag"
	"runtime"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/gitx"
)

func refuses(t *testing.T, name string, err error, want string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("%s: got %v, want %q", name, err, want)
	}
}

func TestRepoNameIsRequired(t *testing.T) {
	env, _ := newEnv("")
	env.Config.Role = config.RoleEdge
	refuses(t, "get", get(context.Background(), env, nil), "usage: gitsi repo get <repo-name>")
	env.Config.Role = config.RoleHub
	refuses(t, "clone", clone(context.Background(), env, nil), "usage: gitsi repo get <repo-name>")
}

func TestPublishRefusesABranchWithoutCommits(t *testing.T) {
	r := newPubRig(t)
	gitCmd(t, r.w, "checkout", "-q", "--orphan", "empty")
	refuses(t, "publish", publish(context.Background(), r.env, nil), "no commits yet")
}

// Commits since the last publish are only counted while the remote branch is what this clone published.
func TestSincePublishNeedsThePublishedTip(t *testing.T) {
	r := newPubRig(t)
	ctx, g := context.Background(), gitx.New("")
	head := gitCmd(t, r.w, "rev-parse", "HEAD")
	gitCmd(t, r.w, "update-ref", "refs/remotes/origin/feature/x", head)
	gitCmd(t, r.w, "config", publishedKey("feature/x"), "origin "+head+" "+head)
	r.commit(r.w, "three", "agent")
	if n, ok := sincePublish(ctx, g, "feature/x", "origin"); !ok || n != 1 {
		t.Fatalf("%d %v", n, ok)
	}
	gitCmd(t, r.w, "update-ref", "refs/remotes/origin/feature/x", "main") // someone else moved it
	if n, ok := sincePublish(ctx, g, "feature/x", "origin"); ok {
		t.Errorf("counted %d over a branch that moved", n)
	}
}

// On the hub the working clone's origin is the bridge: sync uses it.
func TestSyncOnTheHubUsesOrigin(t *testing.T) {
	newPubRig(t)
	cfg := config.Default()
	cfg.Role, cfg.RemoteName = config.RoleHub, "hub"
	if remote, err := syncRemote(context.Background(), gitx.New(""), cfg); err != nil || remote != "origin" {
		t.Fatalf("%q %v", remote, err)
	}
	for url, folder := range map[string]bool{"https://github.com/o/r.git": false, "git@github.com:o/r.git": false, "ssh://git@github.com/o/r.git": false,
		"file:///srv/r.git": true, "/srv/r.git": true, "../r.git": true, "C:/Users/me/r.git": runtime.GOOS == "windows"} {
		if isFolder(url) != folder {
			t.Errorf("isFolder(%q) != %v", url, folder)
		}
	}
	gitCmd(t, ".", "remote", "set-url", "origin", "git@github.com:o/r.git")
	if remote, err := syncRemote(context.Background(), gitx.New(""), cfg); err == nil {
		t.Fatalf("the target repo is %q", remote)
	}
}

func TestNamesGoAnywhereAndNothingElseIsIgnored(t *testing.T) {
	newFlags := func() *flag.FlagSet {
		fs := flag.NewFlagSet("share", flag.ContinueOnError)
		fs.Bool("yes", false, "")
		return fs
	}
	if name, err := parseName(newFlags(), []string{"-yes", "orders-api"}, 1); err != nil || name != "orders-api" {
		t.Errorf("%q %v", name, err)
	}
	if _, err := parseName(newFlags(), []string{"-yes", "main"}, 0); err == nil {
		t.Error("the argument was ignored")
	}
}

// Another message is something new to publish.
func TestPublishSendsAnotherMessage(t *testing.T) {
	r := newPubRig(t)
	r.yes()
	gitCmd(t, r.w, "reset", "-q", "--soft", "main")
	gitCmd(t, r.w, "commit", "-qm", "a better title")
	r.yes()
	if got := gitCmd(t, r.origin, "log", "-1", "--format=%s", "feature/x"); got != "a better title" {
		t.Fatalf("%q\n%s", got, r.out)
	}
}
