package devstackcmd

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"

	"github.com/ShizukaJiku/gitsi/internal/devstack"
	"github.com/ShizukaJiku/gitsi/internal/module"
)

func checkout(ctx context.Context, env *module.Env, args []string) error {
	fs := module.NewFlagSet("devstack checkout", env.Stderr)
	project := fs.String("project", "", "registered hub project name")
	filename := fs.String("manifest", "", "path to the versioned devstack YAML (default devstack.yml)")
	service := fs.String("service", "", "service whose repository to check out")
	dest := fs.String("path", "", "where to create the working copy (defaults to workspace/worktrees/repo)")
	pos, err := module.ParseInterleaved(fs, args)
	if err != nil {
		return err
	}
	if hint := projectHint(ctx, env, pos, "checkout", false); hint != nil {
		return hint
	}
	if len(pos) != 0 || *service == "" {
		return errors.New("usage: gitsi devstack checkout --service component [--project name | --manifest path] [--path dir]")
	}
	file, revision, err := selectManifest(ctx, env, *filename, *project)
	if err != nil {
		return err
	}
	manifest, err := devstack.Read(ctx, devstack.Exec, file)
	if err != nil {
		return err
	}
	if manifest.Mode != "hub" || revision != "" && manifest.Project != *project {
		return errors.New("checkout requires a hub project manifest")
	}
	c, ok := manifest.Components[*service]
	if !ok || c.Repo == "" {
		return fmt.Errorf("component %q has no repository in the selected project", *service)
	}
	lay, err := env.HubLayout(ctx)
	if err != nil {
		return err
	}
	work, err := workspace(env, manifest.Project, true)
	if err != nil {
		return err
	}
	e := devstack.Engine{Manifest: manifest, Work: work, Bridge: filepath.FromSlash(lay.Repos), Run: devstack.ExecOn("hub")}
	result, err := e.CheckoutEditable(ctx, c.Repo, *dest)
	if err != nil {
		return err
	}
	if env.JSON {
		return env.PrintJSON(result)
	}
	fmt.Fprintln(env.Stdout, result.Path)
	return nil
}
