package devstackcmd

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/devstack"
	"github.com/ShizukaJiku/gitsi/internal/hubop"
	"github.com/ShizukaJiku/gitsi/internal/module"
)

func TestHubRegisteredProjectReturnsItsRevisionAndSource(t *testing.T) {
	root := t.TempDir()
	t.Setenv("GITSI_DEVSTACK_HOME", root)
	t.Setenv("DOCKER_CONFIG", t.TempDir())
	work := filepath.Join(root, "shop")
	if err := os.MkdirAll(work, 0o700); err != nil {
		t.Fatal(err)
	}
	manifest := devstack.Manifest{Version: 1, Project: "shop", Mode: "hub", Environments: map[string]devstack.Environment{"dev": {}}}
	document, err := json.Marshal(map[string]devstack.Manifest{"x-devstack": manifest})
	if err != nil {
		t.Fatal(err)
	}
	filename := filepath.Join(work, "devstack.yml")
	if err := os.WriteFile(filename, document, 0o600); err != nil {
		t.Fatal(err)
	}
	registered, err := devstack.RegisterProject(work, filename, manifest)
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.Role = config.RoleHub
	env := &module.Env{Config: cfg}
	raw, err := json.Marshal(request{Project: "shop"})
	if err != nil {
		t.Fatal(err)
	}
	got, err := hubRun(t.Context(), env, "registered", raw, func(hubop.Event) {})
	if err != nil {
		t.Fatal(err)
	}
	info, ok := got.(devstack.Registration)
	if !ok || info.Digest != registered.Digest || info.Source != "current" {
		t.Fatalf("registered project = %#v (%T)", got, got)
	}
}

func TestHubStatusCanObserveAnAppliedRemoteDestination(t *testing.T) {
	root := t.TempDir()
	t.Setenv("GITSI_DEVSTACK_HOME", root)
	t.Setenv("DOCKER_CONFIG", t.TempDir())
	work := filepath.Join(root, "shop")
	if err := os.MkdirAll(work, 0o700); err != nil {
		t.Fatal(err)
	}
	state := map[string]any{
		"source":  filepath.Join(work, "missing-source"),
		"applied": devstack.Plan{Project: "shop", Environment: "dev", Components: []devstack.Planned{{Name: "database", Kind: "remote"}}},
	}
	rawState, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(work, "state.json"), rawState, 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.Role = config.RoleHub
	env := &module.Env{Config: cfg}
	raw, err := json.Marshal(request{Project: "shop", Environment: "dev", Observe: true})
	if err != nil {
		t.Fatal(err)
	}
	got, err := hubRun(t.Context(), env, "status", raw, func(hubop.Event) {})
	if err != nil {
		t.Fatal(err)
	}
	status, ok := got.(devstack.State)
	if !ok || status.Destinations["database"] != "hub gateway unavailable" {
		t.Fatalf("observed hub status = %#v (%T)", got, got)
	}
	if strings.Contains(status.Destinations["database"], "secret") {
		t.Fatalf("unexpected observation: %v", status.Destinations)
	}
}

type registrationFetcher struct {
	*hubFake
	requested []string
	read      func(string) ([]byte, error)
}

func (f *registrationFetcher) Fetch(_ context.Context, remote, local string) error {
	f.requested = append(f.requested, remote)
	raw, err := f.read(remote)
	if err != nil {
		return err
	}
	return os.WriteFile(local, raw, 0o600)
}

func TestEdgeCachesOnlyTheVerifiedRegisteredRevision(t *testing.T) {
	hubWork := t.TempDir()
	t.Setenv("GITSI_DEVSTACK_HOME", t.TempDir())
	manifest := devstack.Manifest{Version: 1, Project: "shop", Mode: "hub", Environments: map[string]devstack.Environment{"dev": {}}}
	document, err := json.Marshal(map[string]devstack.Manifest{"x-devstack": manifest})
	if err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(hubWork, "devstack.yml")
	if err := os.WriteFile(source, document, 0o600); err != nil {
		t.Fatal(err)
	}
	info, err := devstack.RegisterProject(filepath.Join(hubWork, "work"), source, manifest)
	if err != nil {
		t.Fatal(err)
	}
	info.Source = "stale"
	fetch := &registrationFetcher{
		hubFake: &hubFake{ops: map[string]hubop.Handler{"devstack.registered": answer(info)}},
		read:    func(string) ([]byte, error) { return nil, errors.New("temporary SCP failure") },
	}
	env, _, stderr := edgeEnv(fetch.hubFake)
	env.Transport = fetch
	if _, _, err := selectManifest(t.Context(), env, "", "shop"); err == nil || !strings.Contains(err.Error(), "temporary SCP failure") {
		t.Fatalf("failed fetch returned %v", err)
	}
	fetch.read = func(string) ([]byte, error) { return []byte("incorrect archive"), nil }
	if _, _, err := selectManifest(t.Context(), env, "", "shop"); err == nil {
		t.Fatal("cached a corrupt archive")
	}
	fetch.read = os.ReadFile
	filename, digest, err := selectManifest(t.Context(), env, "", "shop")
	if err != nil || digest != info.Digest {
		t.Fatalf("returned %q at revision %q, error %v", filename, digest, err)
	}
	if got, err := os.ReadFile(filename); err != nil || string(got) != string(document) {
		t.Fatalf("cached manifest %q, error %v", got, err)
	}
	fetch.read = func(string) ([]byte, error) { return nil, errors.New("verified revision should already be cached") }
	if next, revision, err := selectManifest(t.Context(), env, "", "shop"); err != nil || next != filename || revision != digest {
		t.Fatalf("cache hit returned %q at revision %q, error %v", next, revision, err)
	}
	if len(fetch.requested) != 3 || fetch.requested[2] != filepath.ToSlash(info.Archive) {
		t.Fatalf("unexpected downloads %v", fetch.requested)
	}
	if !strings.Contains(stderr.String(), "changed after it was registered") {
		t.Fatalf("stale source warning absent: %q", stderr)
	}
}
