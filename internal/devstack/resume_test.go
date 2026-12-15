package devstack

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// A second up of an unchanged selection starts nothing new and builds nothing; a changed Compose file does the full rollout.
func TestApplyResumesAnUnchangedSelection(t *testing.T) {
	e := fixture(t)
	compose := filepath.Join(e.Source, "compose.yaml")
	if err := os.WriteFile(compose, []byte("services: {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var calls [][]string
	run := e.Run
	e.Run = func(ctx context.Context, dir string, env map[string]string, in io.Reader, args ...string) ([]byte, error) {
		calls = append(calls, args)
		return run(ctx, dir, env, in, args...)
	}
	count := func(word string) (n int) {
		for _, c := range calls {
			if slices.Contains(c, word) {
				n++
			}
		}
		return n
	}
	if _, err := e.Apply(t.Context(), []string{"api"}, false); err != nil {
		t.Fatal(err)
	}
	if s, _ := e.Status(); s.Fingerprint == "" {
		t.Fatal("the applied selection kept no fingerprint")
	}
	calls = nil
	if _, err := e.Apply(t.Context(), []string{"api"}, false); err != nil {
		t.Fatal(err)
	}
	if count("build") != 0 || count("stop") != 0 || count("--wait") != 2 || count("--no-recreate") != 2 {
		t.Fatalf("an unchanged up must only check what runs: %v", calls)
	}
	if err := os.WriteFile(compose, []byte("services: {}\n# changed\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	calls = nil
	if _, err := e.Apply(t.Context(), []string{"api"}, false); err != nil {
		t.Fatal(err)
	}
	if count("config") < 2 || !strings.Contains(strings.Join(calls[len(calls)-1], " "), "--wait") {
		t.Fatalf("a changed Compose file must not resume: %v", calls)
	}
	if s, _ := e.Status(); s.Fingerprint == "" {
		t.Fatal("the new deployment kept no fingerprint")
	}
}

// The environment's override and values files are part of what was deployed: editing one must not resume the old containers.
func TestFingerprintFollowsOverrideAndValuesContents(t *testing.T) {
	e := fixture(t)
	e.Manifest.Environments["local"] = Environment{
		Values:    []string{"env.values"},
		Overrides: map[string][]string{"sample": {"override.yaml"}},
	}
	e.Manifest.Compose["sample"] = Group{Files: []string{"compose.yaml"}, Values: []string{"group.values"}}
	write := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(e.Source, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range []string{"compose.yaml", "override.yaml", "env.values", "group.values"} {
		write(f, "one")
	}
	plan, err := e.Resolve(t.Context(), []string{"api"})
	if err != nil {
		t.Fatal(err)
	}
	base := e.selectionFingerprint(plan)
	if base == "" || base != e.selectionFingerprint(plan) {
		t.Fatal("the fingerprint must exist and be stable")
	}
	for _, f := range []string{"override.yaml", "env.values", "group.values"} {
		write(f, "two")
		if e.selectionFingerprint(plan) == base {
			t.Errorf("editing %s did not change the fingerprint", f)
		}
		write(f, "one")
	}
}

// A value that reaches a service only through an env_file appears in the effective model (`compose config` expands it), so
// editing that file must not resume the old containers.
func TestChangedEffectiveEnvironmentDoesNotResume(t *testing.T) {
	e := fixture(t)
	if err := os.WriteFile(filepath.Join(e.Source, "compose.yaml"), []byte("services: {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	value, started := "one", 0
	run := e.Run
	e.Run = func(ctx context.Context, dir string, env map[string]string, in io.Reader, args ...string) ([]byte, error) {
		if slices.Contains(args, "config") && slices.Contains(args, "--format") && !slices.Contains(args, "--no-interpolate") {
			return []byte(strings.Replace(fixtureModel, `"image":"fixture/api"`, `"image":"fixture/api","environment":{"X":"`+value+`"}`, 1)), nil
		}
		if slices.Contains(args, "--wait") && !slices.Contains(args, "--no-recreate") {
			started++
		}
		return run(ctx, dir, env, in, args...)
	}
	for _, step := range []struct {
		value string
		full  bool
	}{{"one", true}, {"one", false}, {"two", true}} {
		value, started = step.value, 0
		if _, err := e.Apply(t.Context(), []string{"api"}, false); err != nil {
			t.Fatal(err)
		}
		if (started > 0) != step.full {
			t.Fatalf("env %q: recreating starts = %d, want full rollout %v", step.value, started, step.full)
		}
	}
}
