package devstack

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestApplyChecksBuildIdentityBeforeResuming(t *testing.T) {
	e := fixture(t)
	for name, contents := range map[string]string{"compose.yaml": "services: {}", "artifact.txt": "one"} {
		if err := os.WriteFile(filepath.Join(e.Source, name), []byte(contents), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"api", "db"} {
		c := e.Manifest.Components[name]
		c.Image = "fixture/" + name
		c.Build = &Build{Command: []string{"test-builder"}}
		if name == "api" {
			c.Build.Inputs = []string{"artifact.txt"}
		}
		e.Manifest.Components[name] = c
	}
	t.Setenv("GITSI_DEVSTACK_PARALLEL", "1")
	images := map[string]string{}
	var built []string
	var progress []string
	e.Progress = func(message string) { progress = append(progress, message) }
	run := e.Run
	e.Run = func(ctx context.Context, dir string, env map[string]string, in io.Reader, args ...string) ([]byte, error) {
		switch {
		case slices.Contains(args, "inspect") && slices.Contains(args, "image"):
			return []byte(images[args[len(args)-1]]), nil
		case slices.Contains(args, "test-builder"):
			built = append(built, env["GITSI_DEVSTACK_COMPONENT"])
			images[env["GITSI_DEVSTACK_IMAGE"]] = "sha256:test"
			return nil, nil
		default:
			return run(ctx, dir, env, in, args...)
		}
	}

	apply := func(want ...string) {
		t.Helper()
		built = nil
		progress = nil
		if _, err := e.Apply(t.Context(), []string{"api"}, false); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(built, want) {
			t.Fatalf("built %v, want %v", built, want)
		}
	}
	apply("db", "api")
	apply()
	if err := os.WriteFile(filepath.Join(e.Source, "compose.yaml"), []byte("# runtime only"), 0o600); err != nil {
		t.Fatal(err)
	}
	apply()
	if !strings.Contains(strings.Join(progress, "\n"), "2 reused, 0 built") {
		t.Fatalf("reuse was not reported: %v", progress)
	}
	if err := os.WriteFile(filepath.Join(e.Source, "artifact.txt"), []byte("two"), 0o600); err != nil {
		t.Fatal(err)
	}
	apply("api")
	delete(images, "fixture/db")
	apply("db")
	if !strings.Contains(strings.Join(progress, "\n"), "image missing or unavailable") {
		t.Fatalf("missing image reason was not reported: %v", progress)
	}
	images["fixture/api"] = "sha256:other"
	apply("api")
}

func TestBuildReusesImageAfterRollbackRestoresTag(t *testing.T) {
	e := fixture(t)
	images := map[string]string{"app:local": "sha256:old", "sha256:new": "sha256:new"}
	e.Run = func(_ context.Context, _ string, _ map[string]string, _ io.Reader, args ...string) ([]byte, error) {
		if slices.Contains(args, "inspect") {
			return []byte(images[args[len(args)-1]]), nil
		}
		if slices.Contains(args, "tag") {
			images[args[len(args)-1]] = args[len(args)-2]
			return nil, nil
		}
		t.Fatalf("unexpected command: %v", args)
		return nil, nil
	}
	s := State{Builds: map[string]string{"api": "key:sha256:new"}, restoredTags: map[string]string{"app:local": "sha256:old"}}
	if reason := e.buildReason(t.Context(), &s, "api", "app:local", "key", true); reason == "" {
		t.Fatal("resume accepted the old tag")
	}
	if reason := e.buildReason(t.Context(), &s, "api", "app:local", "key", false); reason != "" {
		t.Fatalf("build did not reuse the recorded image: %s", reason)
	}
	if images["app:local"] != "sha256:new" {
		t.Fatal("the tag still points at the old image")
	}
}

func TestComposeBuildIdentityTracksBuildSettingsAndContext(t *testing.T) {
	e := fixture(t)
	dir := filepath.Join(e.Source, "ctx")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	write := func(name, contents string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(contents), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("Dockerfile", "FROM scratch")
	write("payload", "one")
	c := e.Manifest.Components["api"]
	model := func(args string) map[string]composeModel {
		raw, err := json.Marshal(map[string]any{"context": dir, "args": map[string]string{"INPUT": args}})
		if err != nil {
			t.Fatal(err)
		}
		return map[string]composeModel{
			c.Group: {Services: map[string]composeService{c.Service: {Image: "api:local", Build: raw}}},
		}
	}
	image, first := e.composeBuildIdentity(t.Context(), c, model("one"))
	if first == "" || image != "api:local" {
		t.Fatalf("identity = %q, %q", image, first)
	}
	if _, changed := e.composeBuildIdentity(t.Context(), c, model("two")); changed == "" || changed == first {
		t.Fatal("changed Docker build arg did not invalidate the image")
	}
	write("payload", "two")
	if _, changed := e.composeBuildIdentity(t.Context(), c, model("one")); changed == "" || changed == first {
		t.Fatal("changed Docker context did not invalidate the image")
	}
}
