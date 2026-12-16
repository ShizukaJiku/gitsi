package devstack

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestBuildRunsRepositoriesInParallelAndOneRepositoryInTurn(t *testing.T) {
	t.Setenv("GITSI_DEVSTACK_PARALLEL", "2")
	commit := strings.Repeat("a", 40)
	var (
		mu      sync.Mutex
		running []string
		peak    int
		overlap bool
		built   []string
	)
	run := func(ctx context.Context, _ string, env map[string]string, _ io.Reader, args ...string) ([]byte, error) {
		switch {
		case args[0] == "git":
			return []byte(commit + "\n"), nil
		case args[0] != "make-image":
			return []byte("sha256:1\n"), nil
		}
		name := env["GITSI_DEVSTACK_COMPONENT"]
		mu.Lock()
		// shared-a and shared-b come from one repository
		if strings.HasPrefix(name, "shared-") && slices.ContainsFunc(running, func(n string) bool { return strings.HasPrefix(n, "shared-") }) {
			overlap = true
		}
		running = append(running, name)
		peak = max(peak, len(running))
		mu.Unlock()
		broken := os.Getenv("GITSI_TEST_BROKEN")
		switch {
		case broken == "":
			time.Sleep(30 * time.Millisecond)
		case name != broken: // it goes on until the failure stops it, or gives its turn to the broken one, which may have come late
			select {
			case <-ctx.Done():
			case <-time.After(500 * time.Millisecond):
			}
		}
		mu.Lock()
		running = slices.DeleteFunc(running, func(n string) bool { return n == name })
		built = append(built, name)
		mu.Unlock()
		if name == broken {
			return nil, errors.New("boom")
		}
		return nil, nil
	}
	engine := func(names []string) (Engine, Plan) {
		dir := t.TempDir()
		e := Engine{Source: dir, Work: filepath.Join(dir, "work"), Run: run, Manifest: Manifest{
			Components: map[string]Component{}, Repositories: map[string]Repository{}}}
		p := Plan{Revisions: map[string]string{}}
		for _, name := range names {
			repo := name
			if strings.HasPrefix(name, "shared-") {
				repo = "shared"
			}
			e.Manifest.Repositories[repo] = Repository{Origin: "https://example.invalid/" + repo, Branch: "main"}
			e.Manifest.Components[name] = Component{Repo: repo, Image: name + ":local", Build: &Build{Command: []string{"make-image"}}}
			p.Revisions[repo] = commit
			p.Components = append(p.Components, Planned{Name: name, Action: "build image and start"})
		}
		return e, p
	}

	e, p := engine([]string{"shared-a", "shared-b", "one", "two"})
	if err := os.MkdirAll(e.Work, 0o700); err != nil {
		t.Fatal(err)
	}
	s := State{Builds: map[string]string{}}
	if err := e.build(context.Background(), p, &s); err != nil {
		t.Fatal(err)
	}
	if len(s.Builds) != 4 || peak != 2 || overlap {
		t.Fatalf("builds=%v peak=%d overlap=%v", s.Builds, peak, overlap)
	}

	t.Setenv("GITSI_TEST_BROKEN", "one")
	built = nil
	e, p = engine([]string{"one", "shared-a", "two", "three", "four", "five"})
	if err := os.MkdirAll(e.Work, 0o700); err != nil {
		t.Fatal(err)
	}
	s = State{Builds: map[string]string{}}
	err := e.build(context.Background(), p, &s)
	// "one" is among the first three, so it has its turn before the last one whatever the order they start in
	if err == nil || !strings.HasPrefix(err.Error(), "one: ") || slices.Contains(built, "five") || s.Builds["one"] != "" {
		t.Fatalf("a failure stops the rest and is reported by name: err=%v built=%v", err, built)
	}
}

func TestBrokenToolNamesTheLinksOfItsInstallation(t *testing.T) {
	root := t.TempDir()
	home, persisted := filepath.Join(root, "tool"), filepath.Join(root, "persisted")
	for _, dir := range []string{filepath.Join(home, "bin"), persisted} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	makeLink(t, filepath.Join(home, "conf"), persisted)
	got := brokenTool("mvn", filepath.Join(home, "bin", "mvn.cmd"), errors.New("cannot read conf/logging"))
	for _, want := range []string{"does not run", "cannot read conf/logging", filepath.Join(home, "conf"), "without links"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q: %s", want, got)
		}
	}
}
