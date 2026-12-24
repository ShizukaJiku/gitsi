// Package repo is the Git repository bridge between edge and hub.
//
// Model: the hub keeps one bare repo per project in ReposDir. The edge sees it as the "hub" remote (config.RemoteName) and
// NEVER changes its branches' upstream: origin stays the target repo.
package repo

import (
	"flag"
	"fmt"

	"github.com/ShizukaJiku/gitsi/internal/module"
)

type mod struct{}

// New returns the module.
func New() module.Module { return mod{} }

func (mod) Name() string { return "repo" }

func (mod) Commands() []module.Command {
	return []module.Command{
		{Group: "repo", Shortcut: true, Name: "share", Summary: "Share the current repo with the hub", Roles: module.Edge, NeedsHub: true, Run: share, Flags: []string{"-branch", "-name", "-no-push", "-remote", "-yes"}},
		{Group: "repo", Name: "get", Summary: "Get a repo from the bridge into a working folder", Roles: module.Both, NeedsHub: true, Run: get, Complete: completeRepos, Flags: []string{"-dest"}},
		{Group: "repo", Shortcut: true, Name: "sync", Summary: "Bring the current branch up to date with the bridge, both ways", Roles: module.Both, Run: syncCmd, Flags: []string{"-remote"}},
		{Group: "repo", Shortcut: true, Name: "publish", Summary: "Push the current branch to origin, as one commit of yours, for the PR", Roles: module.Edge, Run: publish, Flags: []string{"-base", "-remote"}},
		{Group: "repo", Name: "list", JSON: true, Summary: "List the bridge's repos", Roles: module.Both, NeedsHub: true, Run: list},
		{Group: "repo", Name: "status", Summary: "What is left to send or receive (bridge and origin)", Roles: module.Both, Run: repoStatus, Flags: []string{"-fetch"}},
	}
}

// parseName parses args, options in any order and at most limit names, and returns the name ("" when there is none).
func parseName(fs *flag.FlagSet, args []string, limit int) (string, error) {
	pos, err := module.ParseInterleaved(fs, args)
	switch {
	case err != nil:
		return "", err
	case len(pos) > limit:
		return "", fmt.Errorf("unexpected argument: %q", pos[limit])
	case len(pos) == 0:
		return "", nil
	}
	return pos[0], nil
}
