package devstack

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDevelopRequiresReadableAppliedBuildSources(t *testing.T) {
	for _, tc := range []struct {
		name, contents, want string
	}{
		{name: "missing baseline", want: "run up once with the current Gitsi"},
		{name: "malformed baseline", contents: "{", want: "unexpected end of JSON input"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := fixture(t)
			if err := os.MkdirAll(e.Work, 0o700); err != nil {
				t.Fatal(err)
			}
			s := State{Applied: &Plan{Environment: e.Env}, Source: e.Source, effective: "effective-applied"}
			if err := e.save(&s); err != nil {
				t.Fatal(err)
			}
			if tc.contents != "" {
				dir := filepath.Join(e.Work, s.effective)
				if err := os.MkdirAll(dir, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, buildSourcesFile), []byte(tc.contents), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := e.Develop(t.Context(), Development{Service: "api", Repository: "backend", Action: "undo"}); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Develop with %s = %v", tc.name, err)
			}
		})
	}
}

func TestInitRoutesLeavesExistingConfigurationUntouched(t *testing.T) {
	e := fixture(t)
	e.Manifest.Routing = &Routing{Address: "127.0.0.1", Routes: map[string]Route{"api": {Local: "127.0.0.1:8080", Listen: 8080}}}
	if err := os.MkdirAll(filepath.Dir(e.routesFile()), 0o700); err != nil {
		t.Fatal(err)
	}
	want := []byte("operator-managed routes\n")
	if err := os.WriteFile(e.routesFile(), want, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := e.initRoutes(); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(e.routesFile()); err != nil || string(got) != string(want) {
		t.Fatalf("existing route configuration changed: %q, %v", got, err)
	}
}

func TestSwitchRoutesReturnsRouteAndFilesystemErrors(t *testing.T) {
	e := fixture(t)
	e.Manifest.Components["proxy"] = Component{Group: "sample", Service: "proxy"}
	e.Manifest.Routing = &Routing{Proxy: "proxy", Address: "127.0.0.1", Routes: map[string]Route{"api": {Local: "127.0.0.1:8080", Listen: 8080}}}
	p := Plan{Components: []Planned{{Name: "proxy", Compose: "sample/proxy"}}}
	if err := os.MkdirAll(filepath.Dir(e.routesFile()), 0o700); err != nil {
		t.Fatal(err)
	}
	var state State
	if err := e.switchRoutes(t.Context(), p, &state, ""); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing routes file error = %v", err)
	}
	if err := os.WriteFile(e.routesFile(), []byte("old routes"), 0o600); err != nil {
		t.Fatal(err)
	}
	e.Manifest.Environments[e.Env] = Environment{Targets: map[string]Target{"remote": {Port: 9000}}}
	e.Manifest.Routing.Routes = map[string]Route{"remote": {Listen: 9443, Remote: "remote", TLSNameVar: "DEVSTACK_TEST_TLS_NAME"}}
	t.Setenv("DEVSTACK_TEST_TLS_NAME", "")
	p.Components = append(p.Components, Planned{Name: "remote", Kind: "remote"})
	err := e.switchRoutes(t.Context(), p, &state, "")
	if err == nil || !strings.Contains(err.Error(), "must contain a TLS hostname") {
		t.Fatalf("invalid route config error = %v", err)
	}
}
