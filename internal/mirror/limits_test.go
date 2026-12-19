package mirror

import (
	"fmt"
	"strings"
	"testing"
)

// The limits of what one edge may make the hub keep and print, at both sides.
func TestReportLimits(t *testing.T) {
	repos := func(n int) Report {
		r := Report{Edge: "me@edge"}
		for i := range n {
			r.Repos = append(r.Repos, RepoState{Name: fmt.Sprintf("r%d", i)})
		}
		return r
	}
	branches := func(n int) Report {
		r := repos(1)
		for i := range n {
			r.Repos[0].Branches = append(r.Repos[0].Branches, BranchState{Branch: fmt.Sprintf("b%d", i)})
		}
		return r
	}
	failure := func(text string) Report {
		r := branches(1)
		r.Repos[0].Branches[0].Error = text
		return r
	}
	name := strings.Repeat("n", 64)
	for label, c := range map[string]struct {
		r  Report
		ok bool
	}{
		"max repos": {repos(maxRepos), true}, "too many repos": {repos(maxRepos + 1), false},
		"max branches": {branches(maxBranches), true}, "too many branches": {branches(maxBranches + 1), false},
		"max error": {failure(strings.Repeat("e", maxError)), true}, "long error": {failure(strings.Repeat("e", maxError+1)), false},
		"DEL in the error": {failure("a\x7fb"), false},
		"max edge name":    {Report{Edge: name + "@" + name}, true},
		"long user":        {Report{Edge: name + "n@edge"}, false}, "long machine": {Report{Edge: "me@" + name + "n"}, false},
	} {
		if err := c.r.Validate(); (err == nil) != c.ok {
			t.Errorf("%s: %v", label, err)
		}
	}
}
