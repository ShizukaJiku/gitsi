package devstack

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestJavaVersionAndProjectInputs(t *testing.T) {
	for _, value := range []string{"8", "17", "99"} {
		if !javaVersion(value) {
			t.Errorf("javaVersion(%q) = false", value)
		}
	}
	for _, value := range []string{"", "07", "08", "100", "+17", "17.0", " 17"} {
		if javaVersion(value) {
			t.Errorf("javaVersion(%q) = true", value)
		}
	}
	build := Build{Inputs: []string{"src"}, Maven: &MavenImage{Dockerfile: "maven.Dockerfile"}, Docker: &DockerImage{Dockerfile: "docker.Dockerfile", Assets: "assets"}}
	want := []string{"src", "maven.Dockerfile", "docker.Dockerfile", "assets"}
	got := build.projectInputs()
	if len(got) != len(want) {
		t.Fatalf("project inputs = %v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("project inputs = %v, want %v", got, want)
		}
	}
}

func TestLoadRoutingValues(t *testing.T) {
	e := Engine{Work: t.TempDir(), Env: "local", Manifest: Manifest{Environments: map[string]Environment{"local": {Private: "values.json", Variables: map[string]string{"old": "value"}}}}}
	if err := e.loadRoutingValues("effective-one"); err != nil {
		t.Fatalf("no routing configured: %v", err)
	}
	e.Manifest.Routing = &Routing{}
	e.Private = map[string]string{"old": "value"}
	if err := e.loadRoutingValues("effective-one"); err != nil {
		t.Fatalf("missing snapshot falls back to private values: %v", err)
	}
	if e.Private["old"] != "value" {
		t.Fatalf("fallback changed private values: %v", e.Private)
	}
	dir := filepath.Join(e.Work, "effective-two")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "routing-values.json"), []byte(`{"TLS":"host"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := e.loadRoutingValues("effective-two"); err != nil || e.Private["TLS"] != "host" {
		t.Fatalf("loaded values = %v, %v", e.Private, err)
	}
	if err := os.WriteFile(filepath.Join(dir, "routing-values.json"), []byte(`{`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := e.loadRoutingValues("effective-two"); err == nil {
		t.Fatal("malformed routing snapshot accepted")
	}
}

func TestWatchRequiresMirrorAndStopsOnCanceledContext(t *testing.T) {
	e := fixture(t)
	if err := e.Watch(context.Background(), &bytes.Buffer{}); err == nil {
		t.Fatal("watch without a mirror bridge should fail")
	}
	e.Bridge = t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var out bytes.Buffer
	if err := e.Watch(ctx, &out); err != nil {
		t.Fatalf("canceled watcher: %v", err)
	}
	if out.Len() == 0 {
		t.Fatal("watch should report the profile it checked")
	}
}
