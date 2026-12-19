package devstack

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func record(e *Engine) *[]string {
	calls := &[]string{}
	run := e.Run
	e.Run = func(ctx context.Context, dir string, env map[string]string, in io.Reader, args ...string) ([]byte, error) {
		*calls = append(*calls, strings.Join(args, " "))
		return run(ctx, dir, env, in, args...)
	}
	return calls
}

// A service held for debugging never takes the fast path, and one left out of a new selection is stopped.
func TestHeldAndDroppedServices(t *testing.T) {
	e := fixture(t)
	if err := os.WriteFile(filepath.Join(e.Source, "compose.yaml"), []byte("services: {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var reports []string
	e.Progress = func(s string) { reports = append(reports, s) }
	if _, err := e.Apply(t.Context(), []string{"api"}, false); err != nil {
		t.Fatal(err)
	}
	s, err := e.Status()
	if err != nil {
		t.Fatal(err)
	}
	s.Applied.Services = map[string]ServiceVersion{"api": {Hold: true}}
	if err := e.save(&s); err != nil {
		t.Fatal(err)
	}
	p, err := e.Resolve(t.Context(), []string{"api"})
	if err != nil {
		t.Fatal(err)
	}
	reports = nil
	if e.resume(t.Context(), &p, e, &s, time.Now()) || len(reports) != 0 {
		t.Errorf("a held service was resumed: %q", reports)
	}

	s.Applied.Services = nil
	if err := e.save(&s); err != nil {
		t.Fatal(err)
	}
	calls := record(&e)
	if _, err := e.Apply(t.Context(), []string{"worker"}, true); err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(*calls, func(c string) bool { return strings.Contains(c, " stop ") && strings.HasSuffix(c, " api") }) {
		t.Errorf("api was left running: %q", *calls)
	}
}

// undo needs the image that runs now and the exact previous one.
func TestUndoNeedsBothImages(t *testing.T) {
	for want, running := range map[string]string{"cannot record the deployed image": "", "the exact previous image is unavailable": "c1\n"} {
		e := developFailureEngine(t, Component{Group: "sample", Service: "api", Build: &Build{}}, fixtureModel, "current", "")
		previous := filepath.Join(e.Work, "effective-old")
		if err := os.MkdirAll(previous, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(previous, "sample.json"), []byte(fixtureModel), 0o600); err != nil {
			t.Fatal(err)
		}
		setPreviousDeployment(t, e, previousDeployment{Effective: "effective-old", Image: runningImage{ID: "sha256:old", Reference: "fixture/api"}})
		e.Run = func(_ context.Context, _ string, _ map[string]string, _ io.Reader, args ...string) ([]byte, error) {
			switch joined := strings.Join(args, " "); {
			case strings.Contains(joined, " ps -aq "):
				return []byte(running), nil
			case strings.Contains(joined, "com.docker.compose.service"):
				return []byte("api fixture/api sha256:now c1\n"), nil
			case strings.Contains(joined, "image inspect"):
				return []byte("sha256:another\n"), nil
			}
			return nil, nil
		}
		_, err := e.Develop(t.Context(), Development{Action: "undo", Service: "api", Repository: "app"})
		saysIt(t, "undo", err, want)
	}
}

// Stopping part of a selection routed through the proxy leaves no routes marked as applied when the proxy goes.
func TestStopWithoutTheProxyClearsTheRoutesMarker(t *testing.T) {
	e := fixture(t)
	if _, err := e.Apply(t.Context(), []string{"api"}, false); err != nil {
		t.Fatal(err)
	}
	e.Manifest.Routing = &Routing{Proxy: "unrelated"}
	if err := os.WriteFile(e.routesMarker(), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Stop(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(e.routesMarker()); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the routes are still marked as applied: %v", err)
	}
}

// The mirror watch needs the recorded sources of what runs, and does nothing while no branch moved.
func TestWatchBaselineRefusals(t *testing.T) {
	e := fixture(t)
	e.Work, e.Bridge = t.TempDir(), t.TempDir()
	e.Manifest.Mode = "hub"
	e.Manifest.Repositories = map[string]Repository{"shop": {Branch: "main"}}
	revision := strings.Repeat("a", 40)
	state := State{Source: e.Source, Applied: &Plan{Project: "example", Environment: e.Env,
		Components: []Planned{{Name: "api", Kind: "service", Repo: "shop"}}, Revisions: map[string]string{"shop": revision}}}
	data, err := json.Marshal(appliedBuildSources{Manifest: e.Manifest})
	if err != nil {
		t.Fatal(err)
	}
	// a file in the workspace itself is not the record of any deployment
	if err := os.WriteFile(filepath.Join(e.Work, buildSourcesFile), data, 0o600); err != nil {
		t.Fatal(err)
	}
	refresh := func() (string, error) {
		if err := e.save(&state); err != nil {
			t.Fatal(err)
		}
		return e.refreshMirrors(t.Context(), "", &bytes.Buffer{})
	}
	_, err = refresh()
	saysIt(t, "nothing recorded", err, "run up once")
	state.effective = "effective-current"
	_, err = refresh()
	saysIt(t, "record missing", err, "run up once")

	dir := filepath.Join(e.Work, state.effective)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, buildSourcesFile), data, 0o600); err != nil {
		t.Fatal(err)
	}
	e.Run = func(context.Context, string, map[string]string, io.Reader, ...string) ([]byte, error) {
		return []byte(revision + "\n"), nil
	}
	if attempt, err := refresh(); attempt != "" || err != nil {
		t.Errorf("unchanged mirrors: %q %v", attempt, err)
	}
}

// A failed start blames the service that failed, also one that the wave only waited for.
func TestStartFailureNamesTheService(t *testing.T) {
	items := []Planned{{Name: "api", Kind: "service", Compose: "sample/api"}, {Name: "worker", Kind: "service", Compose: "sample/worker"}}
	start := func(wave []Planned, failure string) error {
		e := fixture(t)
		e.Run = func(_ context.Context, _ string, _ map[string]string, _ io.Reader, args ...string) ([]byte, error) {
			if slices.Contains(args, "up") {
				return nil, errors.New(failure)
			}
			return nil, nil
		}
		return e.startWaves(t.Context(), wave, map[string]bool{}, &State{}, false, func(Planned) string { return "" })
	}
	saysIt(t, "alone", start(items[:1], "boom"), "service failed to start")
	saysIt(t, "one of two", start(items, "container p-worker-1 is unhealthy"), "service failed to start")
	saysIt(t, "outside the wave", start(items, "container p-db-1 is unhealthy"), "--- p-db-1 ---")
}

func TestDebugPortMustBePublished(t *testing.T) {
	e := fixture(t)
	s := &State{Pending: &Plan{Services: map[string]ServiceVersion{"api": {DebugPort: 5005}}}}
	saysIt(t, "debug port", e.checkDebugPort(t.Context(), Planned{Name: "api", Kind: "service", Compose: "sample/api"}, s, ""), "was not announced")
}
