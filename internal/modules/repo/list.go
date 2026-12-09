package repo

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/ShizukaJiku/gitsi/internal/bridge"
	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/hubop"
	"github.com/ShizukaJiku/gitsi/internal/module"
	"github.com/ShizukaJiku/gitsi/internal/safe"
)

// HubOps are the operations the hub serves for this module (docs/HUB-OPS.md).
func (mod) HubOps() []module.HubOp {
	return []module.HubOp{{Name: "repo.list", Quick: true, Run: hubList}, {Name: bridge.EnsureOp, Run: hubEnsureBare}}
}

// hubList is repo.list on the hub: its own bridge's repos. It takes no arguments.
func hubList(ctx context.Context, env *module.Env, _ json.RawMessage, _ func(hubop.Event)) (any, error) {
	lay, err := env.HubLayout(ctx)
	if err != nil {
		return nil, err
	}
	names, err := localNames(lay.Repos)
	if names == nil {
		names = []string{}
	}
	return names, err
}

func list(ctx context.Context, env *module.Env, _ []string) error {
	names, err := repoNames(ctx, env)
	if err != nil {
		return err
	}
	if env.JSON {
		if names == nil {
			names = []string{}
		}
		return env.PrintJSON(names)
	}
	if len(names) == 0 {
		if env.Config.Role == config.RoleHub {
			fmt.Fprintln(env.Stdout, "No repos on the bridge yet (the edge creates them with 'gitsi share').")
		} else {
			fmt.Fprintln(env.Stdout, "No repos on the hub yet.")
		}
		return nil
	}
	for _, n := range names {
		fmt.Fprintln(env.Stdout, n)
	}
	return nil
}

// repoNames are the bridge's repos: on the hub, its own folders; on the edge, it asks the hub.
func repoNames(ctx context.Context, env *module.Env) ([]string, error) {
	lay, err := env.HubLayout(ctx)
	if err != nil {
		return nil, err
	}
	if err := safe.Path("repos", lay.Repos); err != nil {
		return nil, err
	}
	if env.Config.Role == config.RoleHub {
		return localNames(lay.Repos)
	}
	var names []string
	if err := env.CallHub(ctx, "repo.list", nil, &names, nil); err != nil {
		return nil, err
	}
	return names, nil
}

// completeRepos proposes the bridge's repos for 'repo get'. Without a reachable hub (or when it is slow), it proposes nothing.
func completeRepos(ctx context.Context, env *module.Env, args []string) []string {
	if len(args) > 0 {
		return nil
	}
	names, _ := repoNames(ctx, env)
	return names
}

// localNames lists this hub's bare bridge repos.
func localNames(reposDir string) ([]string, error) {
	entries, err := os.ReadDir(filepath.FromSlash(reposDir))
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	var names []string
	for _, e := range entries {
		if e.IsDir() && strings.HasSuffix(e.Name(), ".git") {
			names = append(names, strings.TrimSuffix(e.Name(), ".git"))
		}
	}
	return names, nil
}
