package devstack

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDevelopRejectsUnsupportedAppliedServiceActions(t *testing.T) {
	for _, tc := range []struct {
		name, action, service, want string
		component                   Component
		bridge                      bool
	}{
		{name: "service left applied selection", action: "follow", service: "removed", want: "no longer in the applied selection"},
		{name: "service has no build", action: "follow", service: "api", component: Component{Group: "sample", Service: "api"}, bridge: true, want: "no repository build"},
		{name: "debug not declared", action: "debug", service: "api", bridge: true, want: "does not declare JVM debugging"},
		{name: "follow without mirror", action: "follow", service: "api", want: "requires the hub's mirror directory"},
		{name: "undo without prior deployment", action: "undo", service: "api", want: "has no previous deployment"},
		{name: "unknown action", action: "restart", service: "api", want: `unknown development action "restart"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			component := Component{Group: "sample", Service: "api", Build: &Build{}}
			if tc.component.Build == nil && tc.component.Service != "" {
				component = tc.component
			}
			e := developFailureEngine(t, component, fixtureModel, "current", "")
			if tc.bridge {
				e.Bridge = t.TempDir()
			} else {
				e.Bridge = ""
			}
			_, err := e.Develop(t.Context(), Development{Action: tc.action, Service: tc.service, Repository: "app"})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Develop error = %v, want containing %q", err, tc.want)
			}
		})
	}
}

func TestDevelopReturnsPreviousComposeErrors(t *testing.T) {
	t.Run("missing previous snapshot", func(t *testing.T) {
		e := developFailureEngine(t, Component{Group: "sample", Service: "api", Build: &Build{}}, fixtureModel, "current", "")
		setPreviousDeployment(t, e, previousDeployment{Effective: "missing-effective", Image: runningImage{ID: "sha256:old"}})
		_, err := e.Develop(t.Context(), Development{Action: "undo", Service: "api", Repository: "app"})
		if err == nil || !os.IsNotExist(err) {
			t.Fatalf("Develop error = %v, want missing snapshot", err)
		}
	})
	t.Run("previous snapshot lacks selected service", func(t *testing.T) {
		e := developFailureEngine(t, Component{Group: "sample", Service: "api", Build: &Build{}}, fixtureModel, "current", "")
		previous := filepath.Join(e.Work, "effective-old")
		if err := os.MkdirAll(previous, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(previous, "sample.json"), []byte(`{"services":{"db":{"image":"db"}}}`), 0o600); err != nil {
			t.Fatal(err)
		}
		setPreviousDeployment(t, e, previousDeployment{Effective: "effective-old", Image: runningImage{ID: "sha256:old"}})
		_, err := e.Develop(t.Context(), Development{Action: "undo", Service: "api", Repository: "app"})
		if err == nil || !strings.Contains(err.Error(), "api") {
			t.Fatalf("Develop error = %v, want missing previous service", err)
		}
	})
}

func setPreviousDeployment(t *testing.T, e Engine, previous previousDeployment) {
	t.Helper()
	s, err := e.Status()
	if err != nil {
		t.Fatal(err)
	}
	s.previous = map[string]previousDeployment{"api": previous}
	if err := e.save(&s); err != nil {
		t.Fatal(err)
	}
}

func TestKeepHeldConfigsReturnsSnapshotErrors(t *testing.T) {
	e := fixture(t)
	e.Work = t.TempDir()
	item := Planned{Name: "api"}
	plan := Plan{Components: []Planned{item}, Services: map[string]ServiceVersion{"api": {Hold: true, DebugPort: 5005}}}
	if err := e.keepHeldConfigs(&plan, filepath.Join(e.Work, "missing-snapshot"), "", e); err == nil {
		t.Fatal("missing destination snapshot was accepted")
	}
}

func TestAppliedSourcesReturnsFilesystemReadErrors(t *testing.T) {
	e := Engine{Work: t.TempDir()}
	if err := os.WriteFile(filepath.Join(e.Work, "not-a-directory"), []byte("file"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := e.appliedSources(State{effective: "not-a-directory"}); err == nil {
		t.Fatal("non-directory snapshot was accepted")
	}
}
