package devstack

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
)

func TestStopServicesSkipsRetainedAndUntouchedServices(t *testing.T) {
	item := Planned{Name: "api", Kind: "service", Compose: "app/api"}
	e := Engine{Manifest: Manifest{Project: "demo", Compose: map[string]Group{"app": {Files: []string{"compose.yml"}}}}}
	called := false
	e.Run = func(_ context.Context, _ string, _ map[string]string, _ io.Reader, args ...string) ([]byte, error) {
		called = true
		return nil, nil
	}
	if err := e.stopServices(t.Context(), Plan{Components: []Planned{item}}, e, &Plan{Components: []Planned{item}}, nil, nil, "effective"); err != nil {
		t.Fatal(err)
	}
	if called {
		t.Fatal("retained service was stopped")
	}
	if err := e.stopServices(t.Context(), Plan{Components: []Planned{item}}, e, nil, nil, map[string]bool{}, "effective"); err != nil {
		t.Fatal(err)
	}
	if called {
		t.Fatal("untouched service was stopped")
	}
	if err := e.stopServices(t.Context(), Plan{Components: []Planned{{Name: "job", Kind: "job", Compose: "app/job"}}}, e, nil, nil, nil, "effective"); err != nil {
		t.Fatal(err)
	}
	if called {
		t.Fatal("job was stopped as a service")
	}
}

func TestStopServicesReportsMissingPriorService(t *testing.T) {
	e := Engine{Manifest: Manifest{Project: "demo"}}
	err := e.stopServices(t.Context(), Plan{Components: []Planned{{Name: "removed", Compose: "app/api"}}}, e, nil, nil, nil, "effective")
	if err == nil || !strings.Contains(err.Error(), "required to stop previously applied service") {
		t.Fatalf("stop missing service = %v", err)
	}
}

func TestStopServicesStopsInReverseOrderAndReturnsComposeFailure(t *testing.T) {
	failure := errors.New("compose stop failed")
	var stopped []string
	e := Engine{
		Manifest: Manifest{
			Project: "demo",
			Compose: map[string]Group{"app": {Files: []string{"compose.yml"}}},
			Components: map[string]Component{
				"first":  {Group: "app", Service: "first"},
				"second": {Group: "app", Service: "second"},
			},
		},
		Run: func(_ context.Context, _ string, _ map[string]string, _ io.Reader, args ...string) ([]byte, error) {
			stopped = append(stopped, args[len(args)-1])
			if args[len(args)-1] == "first" {
				return nil, failure
			}
			return nil, nil
		},
	}
	prior := Plan{Components: []Planned{{Name: "first", Compose: "app/first"}, {Name: "second", Compose: "app/second"}}}
	err := e.stopServices(t.Context(), prior, e, nil, nil, nil, "effective")
	if !errors.Is(err, failure) || !strings.Contains(err.Error(), "first: stop: compose stop failed") {
		t.Fatalf("stop error = %v", err)
	}
	if strings.Join(stopped, ",") != "second,first" {
		t.Fatalf("stop order = %v, want reverse prior order", stopped)
	}
}
