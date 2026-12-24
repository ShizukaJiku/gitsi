package devstack

import (
	"context"
	"io"
	"maps"
	"os"
	"testing"
)

func TestABroughtImageIsNotBuiltAgainWhileItsSourcesAreTheSame(t *testing.T) {
	e := fixture(t)
	if err := os.MkdirAll(e.Work, 0o700); err != nil {
		t.Fatal(err)
	}
	e.Run = func(context.Context, string, map[string]string, io.Reader, ...string) ([]byte, error) {
		return []byte("sha256:here"), nil
	}
	parts := map[string]string{"recipe": "r", "inputs": "i", "tool PATH": "there", "tool FLAVOR": "x"}
	if err := BringBuilds(e.Work, map[string]BuildRecord{"api": {Key: "there", Image: "sha256:here", Parts: parts}}); err != nil {
		t.Fatal(err)
	}
	reason := func(change func(parts map[string]string)) string {
		t.Helper()
		s, err := e.Status()
		if err != nil {
			t.Fatal(err)
		}
		now := maps.Clone(parts)
		now["tool PATH"], now["tool jdk_release"] = "here", "other"
		change(now)
		return e.jobReason(t.Context(), &s, buildJob{item: Planned{Name: "api"}, c: Component{Image: "api:local", Build: &Build{Env: []string{"FLAVOR"}}}, key: "here", parts: now}, true)
	}
	if got := reason(func(map[string]string) {}); got != "" {
		t.Errorf("built again: %s", got)
	}
	if reason(func(p map[string]string) { p["inputs"] = "other" }) == "" {
		t.Error("other sources did not build")
	}
	if reason(func(p map[string]string) { p["tool FLAVOR"] = "y" }) == "" {
		t.Error("another value of a variable the recipe names did not build")
	}
	s, _ := e.Status()
	if err := e.recordBuild(&s, "api", "api:local", "own", "sha256:here", false); err != nil {
		t.Fatal(err)
	}
	if reason(func(map[string]string) {}) == "" {
		t.Error("what this machine built is compared with its own tools")
	}
}

// Once something is deployed here, the commits of the other hub are of no use.
func TestWhatIsDeployedReplacesTheBroughtCommits(t *testing.T) {
	e := fixture(t)
	if err := os.MkdirAll(e.Work, 0o700); err != nil {
		t.Fatal(err)
	}
	e.Run = func(context.Context, string, map[string]string, io.Reader, ...string) ([]byte, error) {
		return nil, nil
	}
	if err := BringPlan(e.Work, &Plan{Environment: "dev", Revisions: map[string]string{"api": "one"}}); err != nil {
		t.Fatal(err)
	}
	s, err := e.Status()
	if err != nil || s.BroughtPlan == nil {
		t.Fatalf("%+v %v", s, err)
	}
	if err := e.recordSelection(t.Context(), &s, &Plan{Environment: "dev"}, ""); err != nil {
		t.Fatal(err)
	}
	if s.BroughtPlan != nil {
		t.Errorf("%+v", s.BroughtPlan)
	}
}

// What another hub deployed after this one did is what a reserve must hear, until something is deployed here.
func TestAppliedPlanPrefersTheBroughtCommits(t *testing.T) {
	e := fixture(t)
	if err := os.MkdirAll(e.Work, 0o700); err != nil {
		t.Fatal(err)
	}
	s, err := e.Status()
	if err != nil {
		t.Fatal(err)
	}
	s.Applied = &Plan{Environment: "dev", Revisions: map[string]string{"api": "old"}}
	if err := e.save(&s); err != nil {
		t.Fatal(err)
	}
	if err := BringPlan(e.Work, &Plan{Environment: "dev", Revisions: map[string]string{"api": "new"}}); err != nil {
		t.Fatal(err)
	}
	if p, err := AppliedPlan(e.Work); err != nil || p == nil || p.Revisions["api"] != "new" {
		t.Errorf("%+v %v", p, err)
	}
}

func TestWhatWasStoppedByNameStaysOffOnTheNextHub(t *testing.T) {
	from, to := fixture(t), fixture(t)
	for _, e := range []Engine{from, to} {
		if err := os.MkdirAll(e.Work, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	s, err := from.Status()
	if err != nil {
		t.Fatal(err)
	}
	s.Applied, s.Off, s.Without = &Plan{Environment: "dev"}, []string{"reports"}, []string{"mq"}
	if err := from.save(&s); err != nil {
		t.Fatal(err)
	}
	p, err := AppliedPlan(from.Work)
	if err != nil {
		t.Fatal(err)
	}
	if err := BringPlan(to.Work, p); err != nil {
		t.Fatal(err)
	}
	if s, err = to.Status(); err != nil {
		t.Fatal(err)
	}
	e := Engine{Env: "dev"}
	if on, off := e.LeaveOff(s, []string{"api", "reports"}, nil); len(on) != 1 || len(off) != 1 || off[0] != "reports" {
		t.Errorf("on %v off %v", on, off)
	}
	if got := e.LeaveOut(s, nil).Without; len(got) != 1 || got[0] != "mq" {
		t.Errorf("without %v", got)
	}
	to.Run = func(context.Context, string, map[string]string, io.Reader, ...string) ([]byte, error) {
		return nil, nil
	}
	if err := to.recordSelection(t.Context(), &s, &Plan{Environment: "dev", Requested: []string{"api"}}, ""); err != nil {
		t.Fatal(err)
	}
	if len(s.Off) != 1 || len(s.Without) != 1 {
		t.Errorf("the first up here forgot them: %v %v", s.Off, s.Without)
	}
}
