package devstack

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestApplyReturnsLockAndStateReadErrors(t *testing.T) {
	t.Run("lock failure", func(t *testing.T) {
		parent := t.TempDir()
		blocked := filepath.Join(parent, "not-a-directory")
		if err := os.WriteFile(blocked, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		e := fixture(t)
		e.Work = filepath.Join(blocked, "work")
		if _, err := e.Apply(t.Context(), []string{"api"}, false); err == nil {
			t.Fatal("Apply ignored an unavailable workspace lock")
		}
	})

	t.Run("state read failure", func(t *testing.T) {
		e := fixture(t)
		if err := os.MkdirAll(e.Work, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(filepath.Join(e.Work, "state.json"), 0o700); err != nil {
			t.Fatal(err)
		}
		if _, err := e.Apply(t.Context(), []string{"api"}, false); err == nil {
			t.Fatal("Apply ignored an unreadable state path")
		}
	})
}

func TestRunSetupReturnsPrivateValuesErrorBeforeRunningCommand(t *testing.T) {
	e := fixture(t)
	if err := os.MkdirAll(e.Work, 0o700); err != nil {
		t.Fatal(err)
	}
	e.Manifest.Environments["local"] = Environment{Private: "private.json"}
	if err := os.WriteFile(filepath.Join(e.Work, "private.json"), []byte(`{"TOKEN":null}`), 0o600); err != nil {
		t.Fatal(err)
	}
	called := false
	e.Run = func(context.Context, string, map[string]string, io.Reader, ...string) ([]byte, error) {
		called = true
		return nil, nil
	}
	if err := e.RunSetup(t.Context(), Step{Command: []string{"setup"}}); err == nil || !strings.Contains(err.Error(), `private value "TOKEN" must be a string`) {
		t.Fatalf("RunSetup private values error = %v", err)
	}
	if called {
		t.Fatal("setup command ran after private values failed to parse")
	}
}

func TestSwitchRoutesSkipsReloadForMatchingRouteAndMarker(t *testing.T) {
	e := fixture(t)
	e.Manifest.Components["proxy"] = Component{Group: "sample", Service: "proxy"}
	e.Manifest.Routing = &Routing{
		Proxy: "proxy", Address: "127.0.0.1",
		Routes: map[string]Route{"api": {Local: "127.0.0.1:18080", Listen: 18080}},
	}
	if err := e.initRoutes(); err != nil {
		t.Fatal(err)
	}
	p := Plan{Components: []Planned{{Name: "proxy", Compose: "sample/proxy"}}}
	config, err := e.routeConfig(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(e.routesMarker(), []byte(fingerprint(config)), 0o600); err != nil {
		t.Fatal(err)
	}
	runCalls := 0
	e.Run = func(context.Context, string, map[string]string, io.Reader, ...string) ([]byte, error) {
		runCalls++
		return nil, errors.New("routes should not reload")
	}
	var state State
	if err := e.switchRoutes(t.Context(), p, &state, ""); err != nil {
		t.Fatalf("switching unchanged routes: %v", err)
	}
	if runCalls != 0 || state.change != nil {
		t.Fatalf("unchanged routes caused side effects: runner calls=%d change=%+v", runCalls, state.change)
	}
}
