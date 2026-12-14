package devstackcmd

import (
	"slices"

	"github.com/ShizukaJiku/gitsi/internal/devstack"
)

// lastAttempt is what the last up deployed or tried to deploy. A failed up leaves its plan, with the commits it resolved, in
// Pending: retrying it with a corrected value is the usual reason to run up again.
func lastAttempt(s devstack.State) *devstack.Plan {
	if s.Pending != nil {
		return s.Pending
	}
	return s.Applied
}

// configOnlyUp reports whether this up changes only runtime values, not the deployed code or the selection, so the applied
// revisions can be reused instead of resolving branches against origin (the slow mirror/origin check). It compares the freshly
// resolved plan with what is applied: same environment, same selection, same components, repositories and branches, and no
// worktree override. Only the value sources may differ; Compose recreates the containers whose configuration changed. A push to
// origin is NOT picked up on this path (it redeploys the applied commit): --force forces a full resolution and rollout.
func configOnlyUp(p devstack.Plan, applied *devstack.Plan, worktrees int) bool {
	if applied == nil || worktrees > 0 || len(applied.Worktrees) > 0 {
		return false
	}
	if applied.Environment != p.Environment || !equalSet(p.Requested, applied.Requested) || len(p.Components) != len(applied.Components) {
		return false
	}
	prev := make(map[string]devstack.Planned, len(applied.Components))
	for _, c := range applied.Components {
		prev[c.Name] = c
	}
	for _, c := range p.Components {
		if old, ok := prev[c.Name]; !ok || !sameStructure(c, old) {
			return false
		}
	}
	for repo := range p.Revisions {
		if applied.Revisions[repo] == "" { // a repository with no applied commit must be resolved
			return false
		}
	}
	return true
}

// sameStructure compares everything about a component that decides what is deployed, except its value sources (the env part this
// path lets change).
func sameStructure(a, b devstack.Planned) bool {
	return a.Kind == b.Kind && a.Compose == b.Compose && a.Repo == b.Repo && a.Branch == b.Branch &&
		a.Image == b.Image && a.Action == b.Action && slices.Equal(a.Requires, b.Requires)
}

// appliedVersions is the applied commit of each repository in the plan, to pin the deployment without touching origin.
func appliedVersions(p devstack.Plan, applied *devstack.Plan) map[string]string {
	versions := make(map[string]string, len(p.Revisions))
	for repo := range p.Revisions {
		versions[repo] = applied.Revisions[repo]
	}
	return versions
}

func equalSet(a, b []string) bool {
	a, b = slices.Clone(a), slices.Clone(b)
	slices.Sort(a)
	slices.Sort(b)
	return slices.Equal(a, b)
}
