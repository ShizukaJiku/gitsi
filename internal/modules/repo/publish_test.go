package repo

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/gitx"
	"github.com/ShizukaJiku/gitsi/internal/module"
)

func TestPRURL(t *testing.T) {
	cases := map[string]string{
		"https://github.com/acme/app.git":    "https://github.com/acme/app/pull/new/feat",
		"git@github.com:acme/app.git":        "https://github.com/acme/app/pull/new/feat",
		"https://github.com/acme/app":        "https://github.com/acme/app/pull/new/feat",
		"https://gitlab.example.com/a/b.git": "",
	}
	for in, want := range cases {
		if got := prURL(in, "", "feat"); got != want {
			t.Errorf("prURL(%q) = %q, want %q", in, got, want)
		}
	}
	if got := prURL("https://github.com/acme/app", "next", "feat"); got != "https://github.com/acme/app/compare/next...feat?expand=1" {
		t.Error(got)
	}
}

// publish pushes to origin (not to the bridge) and leaves the upstream on origin even if the branch tracked the bridge.
func TestPublishGoesToOriginAndFixesUpstream(t *testing.T) {
	gitEnv(t)
	tmp := t.TempDir()
	bridge := filepath.Join(tmp, "bridge.git")
	origin := filepath.Join(tmp, "origin.git")
	gitCmd(t, tmp, "init", "-q", "--bare", "-b", "main", bridge)
	gitCmd(t, tmp, "init", "-q", "--bare", "-b", "main", origin)
	w := filepath.Join(tmp, "w")
	gitCmd(t, tmp, "init", "-q", "-b", "main", w)
	if err := os.WriteFile(filepath.Join(w, "a"), []byte("a"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitCmd(t, w, "add", ".")
	gitCmd(t, w, "commit", "-qm", "uno")
	gitCmd(t, w, "remote", "add", "hub", bridge)
	gitCmd(t, w, "remote", "add", "origin", origin)
	gitCmd(t, w, "push", "-q", "-u", "hub", "main") // wrong upstream on purpose

	env, out := newEnv("")
	t.Chdir(w)
	if err := publish(context.Background(), env, nil); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if got := gitCmd(t, origin, "log", "--oneline", "main"); !strings.Contains(got, "uno") {
		t.Fatalf("origin did not receive the commit: %s", got)
	}
	if up := gitCmd(t, w, "rev-parse", "--abbrev-ref", "@{u}"); up != "origin/main" {
		t.Fatalf("upstream = %q, want origin/main", up)
	}

	// publishing to the bridge is not allowed
	if err := publish(context.Background(), env, []string{"-remote", "hub"}); err == nil {
		t.Fatal("publish to the bridge must be rejected")
	}
}

func TestPublishNeedsOrigin(t *testing.T) {
	gitEnv(t)
	d := t.TempDir()
	gitCmd(t, d, "init", "-q", "-b", "main")
	t.Chdir(d)
	env, _ := newEnv("")
	if err := publish(context.Background(), env, nil); err == nil || !strings.Contains(err.Error(), "origin") {
		t.Fatalf("expected an error for the missing origin: %v", err)
	}
}

func TestRepoStatus(t *testing.T) {
	gitEnv(t)
	tmp := t.TempDir()
	bridge := filepath.Join(tmp, "bridge.git")
	gitCmd(t, tmp, "init", "-q", "--bare", "-b", "main", bridge)
	w := filepath.Join(tmp, "w")
	gitCmd(t, tmp, "init", "-q", "-b", "main", w)
	commit := func(f string) {
		if err := os.WriteFile(filepath.Join(w, f), []byte(f), 0o644); err != nil {
			t.Fatal(err)
		}
		gitCmd(t, w, "add", ".")
		gitCmd(t, w, "commit", "-qm", f)
	}
	commit("uno")
	gitCmd(t, w, "remote", "add", "hub", bridge)
	gitCmd(t, w, "push", "-q", "hub", "main")
	commit("dos") // 1 to send to the bridge
	if err := os.WriteFile(filepath.Join(w, "dirty"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	env, out := newEnv("")
	t.Chdir(w)
	if err := repoStatus(context.Background(), env, []string{"-fetch"}); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	got := out.String()
	for _, want := range []string{"Branch: main", "Uncommitted changes: 1", "1 to send, 0 to receive", "no 'origin' remote"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
}

// SSH over port 443 is GitHub's way through firewalls; a branch may hold characters a URL reads as something else.
func TestPRURLKeepsHostPortAndBranchApart(t *testing.T) {
	for _, c := range []struct{ remote, branch, want string }{
		{"ssh://git@ssh.github.com:443/acme/app.git", "topic", "https://github.com/acme/app/pull/new/topic"},
		{"git@github.com:acme/app.git", "fix#12", "https://github.com/acme/app/pull/new/fix%2312"},
		{"git@github.com:acme/app.git", "feat/x", "https://github.com/acme/app/pull/new/feat/x"},
		{"git@github.com:123/app.git", "topic", "https://github.com/123/app/pull/new/topic"},
		{"git@notgithub.com:acme/app.git", "topic", ""},
	} {
		if got := prURL(c.remote, "", c.branch); got != c.want {
			t.Errorf("prURL(%q, %q) = %q, want %q", c.remote, c.branch, got, c.want)
		}
	}
}

// During a rebase or on a detached HEAD there is no branch: nothing calls it main.
func TestStatusAndHereSayDetachedHead(t *testing.T) {
	gitEnv(t)
	dir := t.TempDir()
	for _, args := range [][]string{{"init", "-q", "-b", "main"}, {"commit", "-q", "--allow-empty", "-m", "one"}, {"checkout", "-q", "--detach"}} {
		if _, err := gitx.New(dir).Out(context.Background(), args...); err != nil {
			t.Fatal(err)
		}
	}
	t.Chdir(dir)
	out := &strings.Builder{}
	env := &module.Env{Config: config.Default(), Stdout: out, Stderr: out}
	if err := repoStatus(context.Background(), env, nil); err != nil || !strings.Contains(out.String(), "detached HEAD") || strings.Contains(out.String(), "main") {
		t.Errorf("status: %v\n%s", err, out)
	}
	if head, _, err := Here(context.Background(), env); err != nil || !strings.Contains(head, "detached HEAD") {
		t.Errorf("here: %q %v", head, err)
	}
}
