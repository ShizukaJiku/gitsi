package devstack

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestNativeDockerBuildPassesVersionAndKeepsFailureLog(t *testing.T) {
	e := fixture(t)
	e.Work = t.TempDir()
	repository := t.TempDir()
	packageFile := filepath.Join(repository, "package.json")
	env := map[string]string{
		"GITSI_DEVSTACK_REPO":      repository,
		"GITSI_DEVSTACK_COMPONENT": "api",
		"GITSI_DEVSTACK_BRANCH":    "main",
		"GITSI_DEVSTACK_COMMIT":    "abc123",
		"GITSI_DEVSTACK_IMAGE":     "shop/api:test",
	}
	build := &Build{Docker: &DockerImage{
		Dockerfile: "Dockerfile", Assets: "assets", Args: map[string]string{"Z_FLAG": "z", "A_FLAG": "a"},
	}}
	if err := os.WriteFile(packageFile, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	calls := 0
	dockerErr := errors.New("Docker build failed")
	e.Run = func(_ context.Context, dir string, runnerEnv map[string]string, _ io.Reader, args ...string) ([]byte, error) {
		calls++
		if dir != e.Source || args[len(args)-1] != repository {
			t.Fatalf("build directory %q, args %v", dir, args)
		}
		for _, arg := range []string{"devstack=" + filepath.Join(e.Source, "assets"), "APP_VERSION=2.3.4", "GIT_BRANCH=main", "GIT_COMMIT=abc123", "shop/api:test"} {
			if !slices.Contains(args, arg) {
				t.Errorf("build argument %q not found in %v", arg, args)
			}
		}
		if a, z := slices.Index(args, "A_FLAG=a"), slices.Index(args, "Z_FLAG=z"); a < 0 || z < 0 || a >= z {
			t.Fatalf("build arguments not sorted: %v", args)
		}
		if err := os.WriteFile(runnerEnv["GITSI_DEVSTACK_BUILD_LOG"], []byte("fixture failure"), 0o600); err != nil {
			t.Fatal(err)
		}
		return nil, dockerErr
	}
	if err := e.runBuild(t.Context(), build, env); err == nil || !strings.Contains(err.Error(), "application version") || calls != 0 {
		t.Fatalf("invalid package.json returned %v, Docker calls %d", err, calls)
	}
	if err := os.WriteFile(packageFile, []byte(`{"version":"2.3.4"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := e.runBuild(t.Context(), build, env); !errors.Is(err, dockerErr) || !strings.Contains(err.Error(), "build-logs/api.log") || calls != 1 {
		t.Fatalf("failing build returned %v, Docker calls %d", err, calls)
	}
	if got, err := os.ReadFile(filepath.Join(e.Work, "build-logs", "api.log")); err != nil || string(got) != "fixture failure" {
		t.Fatalf("build log %q, error %v", got, err)
	}
}

func TestLatestJarIgnoresMavenSideArtifacts(t *testing.T) {
	dir := t.TempDir()
	at := time.Unix(1700000000, 0)
	for index, name := range []string{"app-1.0.jar", "app-2.0.jar", "app-2.0-sources.jar", "app-2.0-javadoc.jar", "app-2.0-plain.jar", "app-2.0.original.jar"} {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(name), 0o600); err != nil {
			t.Fatal(err)
		}
		modified := at.Add(time.Duration(index) * time.Minute)
		if err := os.Chtimes(path, modified, modified); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := latestJar(dir); err != nil || filepath.Base(got) != "app-2.0.jar" {
		t.Fatalf("latest jar %q, error %v", got, err)
	}
	if _, err := latestJar(t.TempDir()); err == nil {
		t.Fatal("empty Maven output directory was accepted")
	}
}

// The failure is about to cancel the other builds: none may start in the turn it leaves.
func TestAFailedBuildKeepsItsTurn(t *testing.T) {
	failure := errors.New("the compiler failed")
	for _, want := range []error{failure, nil} {
		e := Engine{Work: t.TempDir(), buildSlots: make(chan struct{}, 1), Run: func(context.Context, string, map[string]string, io.Reader, ...string) ([]byte, error) {
			return nil, want
		}}
		if err := e.runBuild(t.Context(), &Build{Command: []string{"make"}}, map[string]string{}); !errors.Is(err, want) {
			t.Fatalf("%v, want %v", err, want)
		}
		if taken := len(e.buildSlots) == 1; taken != (want != nil) {
			t.Errorf("build error %v: turn taken = %v", want, taken)
		}
	}
}
