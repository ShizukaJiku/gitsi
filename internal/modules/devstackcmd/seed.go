package devstackcmd

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/devstack"
	"github.com/ShizukaJiku/gitsi/internal/module"
)

// seedScripts prints the extract script to run on the edge (its connection filled from the edge's values) and the load line
// for the hub. It generates, never runs: the edge owner reads the script before running it, and the hub step is theirs too.
func seedScripts(ctx context.Context, env *module.Env, args []string) error {
	fs := module.NewFlagSet("devstack seed", env.Stderr)
	filename := fs.String("manifest", "", "path to the versioned devstack YAML (default devstack.yml)")
	project := fs.String("project", "", "registered hub project name")
	profile := fs.String("env", "local", "manifest environment")
	pos, err := module.ParseInterleaved(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return errors.New("usage: gitsi devstack seed <destination> [--project name | --manifest path] [--env profile]")
	}
	name := pos[0]
	file, revision, err := selectManifest(ctx, env, *filename, *project)
	if err != nil {
		return err
	}
	manifest, err := devstack.Read(ctx, devstack.Runner(devstack.Exec), file)
	if err != nil {
		return err
	}
	if revision != "" && (manifest.Project != *project || manifest.Mode != "hub") {
		return errors.New("registered manifest does not match the selected hub project")
	}
	if _, ok := manifest.Environments[*profile]; !ok {
		return fmt.Errorf("unknown environment %q", *profile)
	}
	target, ok := manifest.Environments[*profile].Targets[name]
	if !ok {
		return fmt.Errorf("%s is not a remote destination in %q", name, *profile)
	}
	if target.Seed == nil {
		return fmt.Errorf("%s has no seed block to copy its data from", name)
	}
	edge := env.Config.Role == config.RoleEdge && manifest.Mode == "hub"
	work, err := workspace(env, manifest.Project, manifest.Mode == "hub" && !edge)
	if err != nil {
		return err
	}
	e := devstack.Engine{Manifest: manifest, Env: *profile, Work: work, Source: filepath.Dir(file)}
	if err := e.LoadEdgeValues(); err != nil {
		return err
	}
	extract, load, err := e.SeedScripts(name, target)
	if err != nil {
		return err
	}
	if env.JSON {
		return env.PrintJSON(struct {
			Extract string `json:"extract"`
			Load    string `json:"load"`
		}{extract, load})
	}
	fmt.Fprint(env.Stdout, extract)
	fmt.Fprintf(env.Stdout, "\n# Then, on the hub: %s\n", load)
	return nil
}
