package mirrorcmd

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/module"
	"github.com/ShizukaJiku/gitsi/internal/safe"
)

// SyncSelection registers the selected origin branches and returns the commits confirmed on the hub.
func SyncSelection(ctx context.Context, env *module.Env, want []config.MirrorRepo) (map[string]string, error) {
	for _, repo := range want {
		if len(repo.Branches) != 1 {
			return nil, fmt.Errorf("%s: a devstack repository needs exactly one selected branch", repo.Name)
		}
	}
	cfg := env.Config
	release, err := lock()
	if err != nil {
		return nil, err
	}
	defer release()
	current, err := config.Load()
	if err != nil {
		return nil, err
	}
	merged, err := merge(current.Mirror, want)
	if err != nil {
		return nil, err
	}
	if err := safe.Name("user", cfg.Hub.User); err != nil {
		return nil, err
	}
	lay, err := env.HubLayout(ctx)
	if err != nil {
		return nil, err
	}
	if err := safe.Path("repos", lay.Repos); err != nil {
		return nil, err
	}
	for _, repo := range want {
		i := find(current.Mirror, repo.Name)
		dir, err := localDir(repo.Name)
		if err != nil {
			return nil, err
		}
		_, statErr := os.Stat(filepath.Join(dir, "HEAD"))
		if i < 0 || statErr != nil || slices.ContainsFunc(repo.Branches, func(b string) bool {
			return !slices.Contains(current.Mirror.Repos[i].Branches, b)
		}) {
			if err := prepare(ctx, env, lay.Repos, repo); err != nil {
				return nil, fmt.Errorf("%s: %w", repo.Name, err)
			}
		}
	}
	current.Mirror = merged
	if err := current.Save(); err != nil {
		return nil, err
	}
	cfg.Mirror = merged
	st := loadState()
	commits := map[string]string{}
	for _, repo := range want {
		branch := repo.Branches[0]
		dir, err := localDir(repo.Name)
		if err != nil {
			return nil, err
		}
		bridgeURL, err := bridgeFor(env)(ctx, repo.Name)
		if err != nil {
			return nil, err
		}
		check, cancel := context.WithTimeout(ctx, perRepo)
		g := newGit(dir)
		remote, err := g.Out(check, "ls-remote", "--refs", bridgeURL, bridgeRef(branch))
		if err != nil {
			err = prepare(check, env, lay.Repos, repo)
			if err == nil {
				remote, err = g.Out(check, "ls-remote", "--refs", bridgeURL, bridgeRef(branch))
			}
		}
		if err == nil {
			fields := strings.Fields(remote)
			switch {
			case len(fields) == 0:
				// A rebuilt hub or a removed ref invalidates the edge's old push record.
				_, err = g.Out(check, "update-ref", "-d", pushedNS+branch)
			case len(fields) != 2 || fields[1] != bridgeRef(branch):
				err = fmt.Errorf("unexpected mirror ref")
			case fields[0] != ref(check, g, pushedNS+branch):
				// Another edge may have published since this machine last synchronized.
				_, err = g.Out(check, "fetch", "--no-tags", "--quiet", bridgeURL, "+"+bridgeRef(branch)+":"+seedNS+"mirror/"+branch)
				if err == nil {
					_, err = g.Out(check, "update-ref", pushedNS+branch, seedNS+"mirror/"+branch)
				}
			}
		}
		cancel()
		if err != nil {
			return nil, fmt.Errorf("%s: could not confirm mirror branch %s on the hub", repo.Name, branch)
		}
		result := syncRepo(ctx, repo, bridgeFor(env))
		record(env, st, repo, result, now())
		if result.Error != "" {
			return nil, fmt.Errorf("%s: mirror of %s failed", repo.Name, strings.Join(repo.Branches, ", "))
		}
		if len(result.Branches) != 1 || result.Branches[0].Tip == "" {
			return nil, fmt.Errorf("%s: expected one confirmed branch", repo.Name)
		}
		check, cancel = context.WithTimeout(ctx, perRepo)
		remote, err = g.Out(check, "ls-remote", "--refs", "--exit-code", bridgeURL, bridgeRef(branch))
		cancel()
		fields := strings.Fields(remote)
		if err != nil || len(fields) != 2 || fields[1] != bridgeRef(branch) || fields[0] != result.Branches[0].Tip {
			return nil, fmt.Errorf("%s: bridge did not confirm the synchronized branch %s", repo.Name, branch)
		}
		commits[repo.Name] = fields[0]
	}
	if err := st.save(); err != nil {
		return nil, err
	}
	_ = report(ctx, env, st, now())
	return commits, nil
}
