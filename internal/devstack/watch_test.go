package devstack

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
)

func TestMirrorWatchUpdatesAppliedServicesAndHoldsWorktree(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("requires Git")
	}
	ctx := t.Context()
	e := fixture(t)
	e.Manifest.Mode = "hub"
	e.Manifest.Repositories = map[string]Repository{}
	e.Bridge = t.TempDir()
	origin := map[string]string{}
	git := func(dir string, args ...string) string {
		t.Helper()
		out, err := Exec(ctx, dir, nil, nil, append([]string{"git"}, args...)...)
		if err != nil {
			t.Fatalf("git %v: %v", args, err)
		}
		return strings.TrimSpace(string(out))
	}
	advance := func(name, contents string) string {
		t.Helper()
		dir := origin[name]
		if err := os.WriteFile(filepath.Join(dir, "service.txt"), []byte(contents), 0o600); err != nil {
			t.Fatal(err)
		}
		git(dir, "add", "service.txt")
		git(dir, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-qm", contents)
		git(dir, "push", "--quiet", filepath.Join(e.Bridge, name+".git"), "HEAD:refs/gitsi/mirror/main")
		return git(dir, "rev-parse", "HEAD")
	}
	for _, name := range []string{"iam", "backend"} {
		origin[name] = t.TempDir()
		git(origin[name], "init", "--quiet", "-b", "main")
		git(e.Bridge, "init", "--quiet", "--bare", name+".git")
		advance(name, "initial")
		e.Manifest.Repositories[name] = Repository{Origin: "https://unreachable.invalid/" + name, Branch: "main"}
	}
	editable := filepath.Join(t.TempDir(), "iam worktree")
	git(e.Source, "clone", "--quiet", origin["iam"], editable)
	if err := os.WriteFile(filepath.Join(editable, "service.txt"), []byte("local edit"), 0o600); err != nil {
		t.Fatal(err)
	}
	e.Worktrees = map[string]string{"iam": editable}
	for name, repo := range map[string]string{"api": "iam", "worker": "backend"} {
		item := e.Manifest.Components[name]
		item.Repo, item.Image = repo, "fixture/"+name
		item.Build = &Build{Command: []string{"fixture-build"}}
		e.Manifest.Components[name] = item
	}
	run := e.Run
	var built, started []string
	images := map[string]string{}
	failHealth := false
	var mu sync.Mutex // builds of different repositories run at the same time
	e.Run = func(ctx context.Context, dir string, env map[string]string, stdin io.Reader, args ...string) ([]byte, error) {
		switch {
		case args[0] == "git":
			if slices.Contains(args, "ls-remote") {
				t.Fatalf("the hub consulted an origin: %v", args)
			}
			return Exec(ctx, dir, env, stdin, args...)
		case args[0] == "fixture-build":
			mu.Lock()
			defer mu.Unlock()
			built = append(built, env["GITSI_DEVSTACK_COMPONENT"])
			images[env["GITSI_DEVSTACK_IMAGE"]] = fmt.Sprintf("image-%d", len(built))
			return nil, nil
		case slices.Contains(args, "image") && slices.Contains(args, "inspect"):
			mu.Lock()
			defer mu.Unlock()
			return []byte(images[args[len(args)-1]]), nil
		case slices.Contains(args, "--wait"):
			started = append(started, args[len(args)-1])
			if failHealth {
				return nil, errors.New("fixture healthcheck failed")
			}
		}
		return run(ctx, dir, env, stdin, args...)
	}
	initial, err := e.Apply(ctx, []string{"api", "worker"}, false)
	if err != nil {
		t.Fatal(err)
	}
	built, started = nil, nil
	var output bytes.Buffer
	attempted := ""
	tick := func() error {
		var err error
		attempted, err = e.refreshMirrors(ctx, attempted, &output)
		return err
	}
	iam := advance("iam", "origin change for pinned iam")
	if err := tick(); err != nil || !strings.Contains(output.String(), "iam/main reached "+iam) || len(built) != 0 || len(started) != 0 {
		t.Fatalf("first poll after a held deployment should announce the new mirror revision: %s, %v, %v, %v", &output, built, started, err)
	}
	output.Reset()
	if err := tick(); err != nil || output.Len() != 0 {
		t.Fatalf("watch repeated a notice: %s, %v", &output, err)
	}
	backend := advance("backend", "origin change for backend")
	if err := tick(); err != nil || !slices.Equal(built, []string{"worker"}) || !slices.Equal(started, []string{"worker"}) {
		t.Fatalf("watch should apply only the changed component: %v, %v, %v", built, started, err)
	}
	state, err := e.Status()
	if err != nil || state.Applied.Revisions["backend"] != backend ||
		state.Applied.Worktrees["iam"] != initial.Applied.Worktrees["iam"] || state.MirrorNotices["iam"].Commit != iam {
		t.Fatalf("watch did not record the new mirror and retain the local build: %#v, %v", state, err)
	}
	advance("backend", "origin change with failing healthcheck")
	failHealth = true
	if err := tick(); err == nil {
		t.Fatal("expected a healthcheck failure")
	}
	state, err = e.Status()
	if err != nil || state.Applied.Revisions["backend"] != backend || state.Stage != "mirror services" ||
		state.Component != "worker" || state.Restoration != "restored" {
		t.Fatalf("watch did not roll back the failing revision: %#v, %v", state, err)
	}
	count := len(built)
	if err := tick(); err != nil || len(built) != count {
		t.Fatalf("watch retried the same failed revision: %v, %v", built, err)
	}
}
