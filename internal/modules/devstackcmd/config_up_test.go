package devstackcmd

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/devstack"
)

func deployed(revisions map[string]string) *devstack.Plan {
	p := &devstack.Plan{Environment: "dev", Revisions: revisions}
	for _, repo := range slices.Sorted(maps.Keys(revisions)) {
		p.Components = append(p.Components, devstack.Planned{Name: repo, Kind: "service", Repo: repo, Branch: "main"})
	}
	return p
}

func TestPinnedVersions(t *testing.T) {
	next := *deployed(map[string]string{"api": "", "web": "", "new": ""})
	base := func() *devstack.Plan { return deployed(map[string]string{"api": "a1", "web": "w1"}) }
	edit := func(f func(*devstack.Plan)) *devstack.Plan { p := base(); f(p); return p }
	for name, c := range map[string]struct {
		state  devstack.State
		update updateMode
		want   map[string]string
	}{
		"first up":       {devstack.State{}, updateMode{}, map[string]string{}},
		"again":          {devstack.State{Applied: base()}, updateMode{}, map[string]string{"api": "a1", "web": "w1"}},
		"update":         {devstack.State{Applied: base()}, updateMode{all: true}, map[string]string{}},
		"update one":     {devstack.State{Applied: base()}, updateMode{all: true, only: []string{"api"}}, map[string]string{"web": "w1"}},
		"failed attempt": {devstack.State{Applied: base(), Pending: deployed(map[string]string{"api": "a2", "web": ""})}, updateMode{}, map[string]string{"api": "a2", "web": "w1"}},
		"another environment": {devstack.State{Applied: edit(func(p *devstack.Plan) { p.Environment = "local" })}, updateMode{},
			map[string]string{}},
		"another branch": {devstack.State{Applied: edit(func(p *devstack.Plan) { p.Components[0].Branch = "feature" })}, updateMode{},
			map[string]string{"web": "w1"}},
		"a worktree": {devstack.State{Applied: edit(func(p *devstack.Plan) { p.Worktrees = map[string]devstack.WorktreeVersion{"api": {}} })}, updateMode{},
			map[string]string{"web": "w1"}},
		"followed": {devstack.State{Applied: edit(func(p *devstack.Plan) {
			p.Services = map[string]devstack.ServiceVersion{"api": {Commit: "a3"}, "web": {Commit: "w-debug", Hold: true}}
		})}, updateMode{}, map[string]string{"api": "a3", "web": "w1"}},
		"brought from another hub": {devstack.State{Applied: base(), Pending: deployed(map[string]string{"web": "w0"}), BroughtPlan: deployed(map[string]string{"api": "a5"})}, updateMode{},
			map[string]string{"api": "a5"}},
		"brought, and a failed attempt": {devstack.State{Applied: base(), Pending: deployed(map[string]string{"web": "w6"}), BroughtPlan: deployed(map[string]string{"api": "a5", "web": "w5"}), BroughtTried: true}, updateMode{},
			map[string]string{"api": "a5", "web": "w6"}},
		"brought, and updated": {devstack.State{BroughtPlan: deployed(map[string]string{"api": "a5"})}, updateMode{all: true}, map[string]string{}},
	} {
		got, err := pinnedVersions(next, c.state, c.update)
		if err != nil || !maps.Equal(got, c.want) {
			t.Errorf("%s: %v, %v; want %v", name, got, err, c.want)
		}
	}
	if _, err := pinnedVersions(next, devstack.State{}, updateMode{all: true, only: []string{"other"}}); err == nil || !strings.Contains(err.Error(), "--service other") {
		t.Errorf("a service out of the selection: %v", err)
	}
	if got := missing(next, map[string]string{"api": "a1"}); !slices.Equal(got, []string{"new", "web"}) {
		t.Errorf("missing: %v", got)
	}
}

func TestUpdateModeValidation(t *testing.T) {
	m := devstack.Manifest{Components: map[string]devstack.Component{"api": {Repo: "api"}, "db": {}}}
	for _, c := range []struct {
		mode updateMode
		ok   bool
	}{{updateMode{}, true}, {updateMode{all: true, only: []string{"api"}}, true}, {updateMode{only: []string{"api"}}, false},
		{updateMode{all: true, only: []string{"db"}}, false}, {updateMode{all: true, only: []string{"nope"}}, false}} {
		if err := c.mode.validate(m); (err == nil) != c.ok {
			t.Errorf("%+v: %v", c.mode, err)
		}
	}
}
