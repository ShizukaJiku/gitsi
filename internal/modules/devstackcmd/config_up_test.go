package devstackcmd

import (
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/devstack"
)

func applied() *devstack.Plan {
	return &devstack.Plan{
		Environment: "hibrido",
		Requested:   []string{"transferencias"},
		Components: []devstack.Planned{
			{Name: "api", Kind: "service", Compose: "app/api", Repo: "api", Branch: "develop", Image: "api:dev", Action: "build image and run service", Values: []string{"a.env"}},
			{Name: "db", Kind: "service", Compose: "infra/db", Image: "postgres", Action: "run service"},
		},
		Revisions: map[string]string{"api": "deadbeef"},
	}
}

// requested is what Resolve produced for the same selection: same structure, only the value sources may differ.
func requested() devstack.Plan {
	p := *applied()
	p.Components = []devstack.Planned{
		{Name: "api", Kind: "service", Compose: "app/api", Repo: "api", Branch: "develop", Image: "api:dev", Action: "build image and run service", Values: []string{"a.env", "override.env"}},
		{Name: "db", Kind: "service", Compose: "infra/db", Image: "postgres", Action: "run service"},
	}
	p.Revisions = map[string]string{"api": ""} // edge has the keys but not yet the commits
	return p
}

func TestLastAttempt(t *testing.T) {
	ok, failed := applied(), applied()
	failed.Revisions = map[string]string{"api": "cafe"}
	if got := lastAttempt(devstack.State{Applied: ok, Pending: failed}); got != failed {
		t.Fatal("a failed up must be retried with its own revisions")
	}
	if got := lastAttempt(devstack.State{Applied: ok}); got != ok {
		t.Fatal("without a failed attempt the applied plan is the reference")
	}
}

func TestConfigOnlyUp(t *testing.T) {
	if !configOnlyUp(requested(), applied(), 0) {
		t.Fatal("a value-only change must take the fast path")
	}
	if got := appliedVersions(requested(), applied()); got["api"] != "deadbeef" {
		t.Fatalf("fast path must pin the applied commit, got %q", got["api"])
	}

	mutate := func(f func(*devstack.Plan)) devstack.Plan {
		p := requested()
		f(&p)
		return p
	}
	cases := map[string]devstack.Plan{
		"different branch":    mutate(func(p *devstack.Plan) { p.Components[0].Branch = "feature" }),
		"different repo":      mutate(func(p *devstack.Plan) { p.Components[0].Repo = "other" }),
		"different image":     mutate(func(p *devstack.Plan) { p.Components[0].Image = "api:next" }),
		"different action":    mutate(func(p *devstack.Plan) { p.Components[0].Action = "run service" }),
		"new component":       mutate(func(p *devstack.Plan) { p.Components = append(p.Components, devstack.Planned{Name: "cache"}) }),
		"different selection": mutate(func(p *devstack.Plan) { p.Requested = []string{"otra"} }),
		"different env":       mutate(func(p *devstack.Plan) { p.Environment = "dev" }),
	}
	for name, p := range cases {
		if configOnlyUp(p, applied(), 0) {
			t.Errorf("%s: must fall through to a full resolution", name)
		}
	}

	if configOnlyUp(requested(), nil, 0) {
		t.Error("no applied selection: must resolve fully")
	}
	if configOnlyUp(requested(), applied(), 1) {
		t.Error("a worktree override must resolve from the working copy")
	}
	withWorktree := applied()
	withWorktree.Worktrees = map[string]devstack.WorktreeVersion{"api": {}}
	if configOnlyUp(requested(), withWorktree, 0) {
		t.Error("a previously applied worktree must resolve fully")
	}
	noCommit := applied()
	noCommit.Revisions = map[string]string{}
	if configOnlyUp(requested(), noCommit, 0) {
		t.Error("a repository with no applied commit must be resolved")
	}
}
