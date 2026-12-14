package devstack

import "testing"

func TestRetainDevelopmentSkipsHeldServiceMissingFromAppliedComponents(t *testing.T) {
	item := Planned{Name: "api", Kind: "service", Repo: "api", Image: "fixture/api"}
	applied := &Plan{
		Environment: "local",
		Services:    map[string]ServiceVersion{"api": {Hold: true}},
	}
	next := Plan{Environment: "local", Components: []Planned{item}}

	if err := (Engine{}).retainDevelopment(&next, applied, Engine{}); err != nil {
		t.Fatalf("retainDevelopment returned error for stale held service: %v", err)
	}
	if len(next.Services) != 0 {
		t.Fatalf("stale held service was retained: %#v", next.Services)
	}
}
