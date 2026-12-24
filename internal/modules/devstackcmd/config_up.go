package devstackcmd

import (
	"fmt"
	"maps"
	"slices"

	"github.com/ShizukaJiku/gitsi/internal/devstack"
)

// updateMode says whose commits an up brings from the origin: nobody's, everybody's (all), or only those of some services.
type updateMode struct {
	all   bool
	only  []string
	named []string // the components --service names: what was off among them starts again
}

func (u updateMode) validate(m devstack.Manifest) error {
	if len(u.only) > 0 && !u.all {
		return fmt.Errorf("-only says whose new commits -update brings: use it with -update")
	}
	for _, name := range u.only {
		if c, ok := m.Components[name]; !ok || c.Repo == "" {
			return fmt.Errorf("-only %s: it is not a service with a repository in this project", name)
		}
	}
	return nil
}

// pinnedVersions is the commit each repository of the plan keeps: the one the last up deployed or, when it failed, tried to
// deploy. What is missing is resolved from its branch: a repository never deployed in this environment, one whose branch changed
// or that ran from a worktree, and what update asks for.
func pinnedVersions(p devstack.Plan, s devstack.State, update updateMode) (map[string]string, error) {
	fresh := map[string]bool{}
	for _, name := range update.only {
		i := slices.IndexFunc(p.Components, func(c devstack.Planned) bool { return c.Name == name })
		if i < 0 {
			return nil, fmt.Errorf("-only %s: it is not in the selection; add it with --service %s", name, name)
		}
		fresh[p.Components[i].Repo] = true
	}
	pins := map[string]string{}
	if update.all && len(update.only) == 0 {
		return pins, nil
	}
	branches := repoBranches(p)
	last := []*devstack.Plan{s.Applied, s.Pending} // the failed attempt, when there is one, has the last word
	if s.BroughtPlan != nil {                      // another hub deployed after this one did
		if last = []*devstack.Plan{s.BroughtPlan}; s.BroughtTried {
			last = append(last, s.Pending)
		}
	}
	for _, previous := range last {
		if previous == nil || previous.Environment != p.Environment {
			continue
		}
		before := repoBranches(*previous)
		for repo := range p.Revisions {
			_, worktree := previous.Worktrees[repo]
			if commit := previous.Revisions[repo]; commit != "" && !worktree && !fresh[repo] && before[repo] == branches[repo] {
				pins[repo] = commit
			}
		}
		for _, c := range previous.Components { // devstack follow moves one service on, not the record of its repository
			if v := previous.Services[c.Name]; pins[c.Repo] != "" && !v.Hold && v.Commit != "" {
				pins[c.Repo] = v.Commit
			}
		}
	}
	return pins, nil
}

func repoBranches(p devstack.Plan) map[string]string {
	branches := map[string]string{}
	for _, c := range p.Components {
		if c.Repo != "" {
			branches[c.Repo] = c.Branch
		}
	}
	return branches
}

// describePins says which commits an up keeps, for its progress.
func describePins(pins map[string]string, total int) string {
	if len(pins) == total {
		return "Keeping the deployed commits (-update brings new ones)"
	}
	return fmt.Sprintf("Keeping the deployed commits of %d of %d repositories", len(pins), total)
}

// missing are the repositories of the plan without a pinned commit, sorted.
func missing(p devstack.Plan, pins map[string]string) []string {
	repos := slices.Sorted(maps.Keys(p.Revisions))
	return slices.DeleteFunc(repos, func(repo string) bool { return pins[repo] != "" })
}
