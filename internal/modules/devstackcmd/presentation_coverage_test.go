package devstackcmd

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/devstack"
	"github.com/ShizukaJiku/gitsi/internal/module"
)

func TestListingRenderers(t *testing.T) {
	if got := columns(nil); len(got) != 0 {
		t.Fatalf("empty columns = %v", got)
	}
	got := columns([][]string{{"name", "short"}, {"longer", "last value"}})
	if len(got) != 2 || got[0] != "name    short" || got[1] != "longer  last value" {
		t.Fatalf("aligned columns = %q", got)
	}
	var out bytes.Buffer
	writeSection(&out, "Empty", nil)
	if out.Len() != 0 {
		t.Fatalf("empty section emitted %q", out.String())
	}
	writeSection(&out, "Items", [][]string{{"a", "one"}, {"bb", "two"}})
	if got := out.String(); !strings.Contains(got, "Items (2)") || !strings.Contains(got, "   a   one") {
		t.Fatalf("section output = %q", got)
	}
}

func TestAppliedSummaryRendersComponentKinds(t *testing.T) {
	worktree := devstack.WorktreeVersion{Branch: "feature", Commit: "1234567890", Dirty: true}
	p := devstack.Plan{Project: "shop", Environment: "dev", Components: []devstack.Planned{
		{Name: "api", Kind: "service", Repo: "orders", Reasons: []string{"dependency", "selected"}},
		{Name: "worker", Kind: "service", Repo: "jobs"},
		{Name: "postgres", Kind: "container", Action: "create"},
		{Name: "seed", Kind: "job"},
		{Name: "database", Kind: "remote", Protocol: "postgres"},
		{Name: "alias", Kind: "virtual"},
	}, Services: map[string]devstack.ServiceVersion{
		"api":    {Branch: worktree.Branch, Commit: worktree.Commit, Worktree: &worktree, DebugPort: 5005},
		"worker": {Commit: "abcdef0123456789"},
	}}
	if got := detail(p, p.Components[4], map[string]string{"database": "online"}); got != "remote postgres (online)" {
		t.Fatalf("remote detail = %q", got)
	}
	if got := detail(p, p.Components[5], nil); got != "local" {
		t.Fatalf("virtual detail = %q", got)
	}
	if got := detail(p, p.Components[3], nil); got != "ran" {
		t.Fatalf("job detail = %q", got)
	}
	if got := why([]string{"dependency", "selected"}); got != "selected" {
		t.Fatalf("selected reason = %q", got)
	}
	if got := why([]string{"dependency", "changed"}); got != "dependency +1" {
		t.Fatalf("dependency reason = %q", got)
	}
	var out bytes.Buffer
	printApplied(&out, p, map[string]string{"database": "online"}, nil)
	for _, want := range []string{"shop (dev): 5 components", "Services (2)", "feature@1234567890 (local copy) debug:5005", "abcdef01", "Infrastructure (1)", "Jobs (1)", "Destinations (2)", "postgres (online)", "selected"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("applied output misses %q: %s", want, out.String())
		}
	}
}

func TestRoutesOutputAndMissingAppliedRoutes(t *testing.T) {
	var out bytes.Buffer
	env := &module.Env{Stdout: &out}
	reply := routesReply{
		Listeners: map[string]string{"z-edge": "host:2", "a-edge": "host:1"},
		Rows:      []devstack.RouteRow{{Destination: "db", Consumer: "api", Name: "db", Resolves: "10.0.0.2"}},
		InStack:   []devstack.DestinationRow{{Destination: "cache", ServedBy: "redis", Selected: true}},
	}
	if err := printRoutes(env, reply, false); err != nil {
		t.Fatal(err)
	}
	if got := out.String(); !strings.HasPrefix(got, "a-edge: host:1\nz-edge: host:2\n") || !strings.Contains(got, "api") || !strings.Contains(got, "cache") {
		t.Fatalf("routes output = %q", got)
	}
	out.Reset()
	if err := printRoutes(env, routesReply{}, false); err != nil || !strings.Contains(out.String(), "no remote or in-stack destinations") {
		t.Fatalf("empty routes = %q, %v", out.String(), err)
	}
	out.Reset()
	if err := printRoutes(env, reply, true); err != nil || !strings.Contains(out.String(), `"listeners"`) {
		t.Fatalf("JSON routes = %q, %v", out.String(), err)
	}
	if _, err := liveRoutes(context.Background(), devstack.Engine{}); err == nil || !strings.Contains(err.Error(), "nothing is applied") {
		t.Fatalf("missing live routes error = %v", err)
	}
}

func TestLiveRoutesValidatesAppliedProfileAndReadsAppliedSource(t *testing.T) {
	work := t.TempDir()
	e := devstack.Engine{Work: work, Env: "local", Source: work, Manifest: devstack.Manifest{
		Environments: map[string]devstack.Environment{"local": {}},
	}}
	writeState := func(data string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(work, "state.json"), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeState(`{"applied":{"environment":"other"}}`)
	if _, err := liveRoutes(context.Background(), e); err == nil || !strings.Contains(err.Error(), "nothing is applied") {
		t.Fatalf("another profile's routes = %v", err)
	}
	writeState(`{"source":"missing-applied-source","applied":{"environment":"local"}}`)
	if _, err := liveRoutes(context.Background(), e); err == nil {
		t.Fatal("unreadable applied manifest accepted")
	}
	state, err := json.Marshal(devstack.State{Applied: &devstack.Plan{Project: "shop", Environment: "local"}})
	if err != nil {
		t.Fatal(err)
	}
	writeState(string(state))
	reply, err := liveRoutes(context.Background(), e)
	if err != nil || len(reply.Rows) != 0 || len(reply.InStack) != 0 || len(reply.Listeners) != 0 {
		t.Fatalf("empty applied route set = %+v, %v", reply, err)
	}
}
