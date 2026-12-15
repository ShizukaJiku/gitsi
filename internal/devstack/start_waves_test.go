package devstack

import (
	"context"
	"io"
	"slices"
	"testing"
)

func TestStartWavesStartsIndependentServicesTogether(t *testing.T) {
	e := fixture(t)
	var starts [][]string
	e.Run = func(_ context.Context, _ string, _ map[string]string, _ io.Reader, args ...string) ([]byte, error) {
		if slices.Contains(args, "up") {
			starts = append(starts, slices.Clone(args[len(args)-2:]))
		}
		return nil, nil
	}
	items := []Planned{
		{Name: "api", Kind: "service", Compose: "sample/api", Requires: []string{"db"}},
		{Name: "worker", Kind: "service", Compose: "sample/worker", Requires: []string{"db"}},
	}
	ready := map[string]bool{"db": true}
	if err := e.startWaves(t.Context(), items, ready, &State{}, false, func(Planned) string { return "" }); err != nil {
		t.Fatal(err)
	}
	if len(starts) != 1 || !slices.Equal(starts[0], []string{"api", "worker"}) {
		t.Fatalf("start calls = %v, want one call for api and worker", starts)
	}
}

func TestStartWavesWaitsForDependenciesBetweenServices(t *testing.T) {
	e := fixture(t)
	var starts [][]string
	e.Run = func(_ context.Context, _ string, _ map[string]string, _ io.Reader, args ...string) ([]byte, error) {
		if slices.Contains(args, "up") {
			starts = append(starts, slices.Clone(args[len(args)-1:]))
		}
		return nil, nil
	}
	items := []Planned{
		{Name: "api", Kind: "service", Compose: "sample/api", Requires: []string{"db"}},
		{Name: "worker", Kind: "service", Compose: "sample/worker", Requires: []string{"api"}},
	}
	ready := map[string]bool{"db": true}
	if err := e.startWaves(t.Context(), items, ready, &State{}, false, func(Planned) string { return "" }); err != nil {
		t.Fatal(err)
	}
	if len(starts) != 2 || !slices.Equal(starts[0], []string{"api"}) || !slices.Equal(starts[1], []string{"worker"}) {
		t.Fatalf("start waves = %v, want api followed by worker", starts)
	}
}

func TestStartWavesSkipsHealthyServicesOnResume(t *testing.T) {
	e := fixture(t)
	var starts [][]string
	e.Run = func(_ context.Context, _ string, _ map[string]string, _ io.Reader, args ...string) ([]byte, error) {
		if slices.Contains(args, "ps") {
			return []byte("{\"Service\":\"api\",\"State\":\"running\",\"Health\":\"healthy\"}\n{\"Service\":\"worker\",\"State\":\"exited\",\"Health\":\"\"}\n"), nil
		}
		if slices.Contains(args, "up") {
			starts = append(starts, slices.Clone(args[len(args)-1:]))
		}
		return nil, nil
	}
	items := []Planned{
		{Name: "api", Kind: "service", Compose: "sample/api", Requires: []string{"db"}},
		{Name: "worker", Kind: "service", Compose: "sample/worker", Requires: []string{"db"}},
	}
	if err := e.startWaves(t.Context(), items, map[string]bool{"db": true}, &State{}, true, func(Planned) string { return "" }); err != nil {
		t.Fatal(err)
	}
	if len(starts) != 1 || !slices.Equal(starts[0], []string{"worker"}) {
		t.Fatalf("start calls = %v, want only unhealthy worker", starts)
	}
}

func TestFailedContainerIgnoresWaitingLines(t *testing.T) {
	output := " Container ds-x-local-notifier-1 Waiting\n Container ds-x-local-countries-1 Waiting\ncontainer ds-x-local-countries-1 is unhealthy"
	if failedContainer(output, "notifier") || !failedContainer(output, "countries") {
		t.Fatal("only the container Compose reports as unhealthy has failed")
	}
}
