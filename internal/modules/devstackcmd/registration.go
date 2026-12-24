package devstackcmd

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/devstack"
	"github.com/ShizukaJiku/gitsi/internal/module"
	"github.com/ShizukaJiku/gitsi/internal/policy"
	"github.com/ShizukaJiku/gitsi/internal/progress"
	"github.com/ShizukaJiku/gitsi/internal/safe"
	"github.com/ShizukaJiku/gitsi/internal/transport"
)

func registerProject(ctx context.Context, env *module.Env, args []string) error {
	fs := module.NewFlagSet("devstack register", env.Stderr)
	file := fs.String("manifest", "devstack.yml", "path to the versioned devstack YAML")
	pos, err := module.ParseInterleaved(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 0 {
		return errors.New("usage: gitsi devstack register [--manifest path]")
	}
	path, err := filepath.Abs(*file)
	if err != nil {
		return err
	}
	manifest, err := devstack.Read(ctx, devstack.Exec, path)
	if err != nil {
		return err
	}
	if manifest.Mode != "hub" {
		return errors.New("registration requires a manifest with mode: hub")
	}
	work, err := workspace(env, manifest.Project, true)
	if err != nil {
		return err
	}
	info, err := devstack.RegisterProject(work, path, manifest)
	if err != nil {
		return err
	}
	if env.JSON {
		return env.PrintJSON(map[string]any{"project": manifest.Project, "sha256": info.Digest, "unchanged": info.Unchanged})
	}
	if info.Unchanged {
		fmt.Fprintf(env.Stdout, "Unchanged: %s is already registered (%s).\n", manifest.Project, progress.ShortDigest(info.Digest))
		return nil
	}
	fmt.Fprintf(env.Stdout, "Registered %s (%s).\n", manifest.Project, progress.ShortDigest(info.Digest))
	return nil
}

// selectManifest returns the local source and, for registered projects, the pinned revision.
func selectManifest(ctx context.Context, env *module.Env, filename, project string) (string, string, error) {
	if project == "" {
		if filename == "" {
			filename = "devstack.yml"
		}
		file, err := filepath.Abs(filename)
		return file, "", err
	}
	if filename != "" || !projectName.MatchString(project) || safe.FileName(project) != nil {
		return "", "", errors.New("use --project with a registered project name or --manifest with a file path")
	}
	if env.Config.Role == config.RoleEdge {
		return fetchRegisteredProject(ctx, env, project)
	}
	work, err := workspace(env, project, true)
	if err != nil {
		return "", "", err
	}
	info, dir, err := devstack.RegisteredProject(work, "")
	if err != nil {
		return "", "", fmt.Errorf("registered project %s: %w", project, err)
	}
	warnStale(env, devstack.SourceState(work), project)
	return filepath.Join(dir, "devstack.yml"), info.Digest, nil
}

// warnStale says, never acting on it, that the hub's source folder no longer matches the revision that will run: registering
// silently would change what runs without anyone asking. "unknown" (the folder moved) says nothing: it cannot be compared.
func warnStale(env *module.Env, state, project string) {
	if state == "stale" {
		fmt.Fprintf(env.Stderr, "Warning: the hub's source for %s changed after it was registered; the registered revision runs. Run `gitsi devstack register` on the hub to use the new one.\n", project)
	}
}

// notRegistered explains why the registered revision of a project cannot be used: mostly, there is none by that name.
func notRegistered(work, project string, err error) error {
	if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("registered project %s: %w", project, err)
	}
	known := "none"
	if registered, lerr := devstack.Registered(filepath.Dir(work)); lerr == nil && len(registered) > 0 {
		known = strings.Join(slices.Sorted(maps.Keys(registered)), ", ")
	}
	return fmt.Errorf("no project %s is registered on the hub (registered: %s). To register it, on the hub: gitsi devstack register -manifest <file>", project, known)
}

func fetchRegisteredProject(ctx context.Context, env *module.Env, project string) (string, string, error) {
	if err := policy.Check(env.Config.Policy, policy.Exec); err != nil {
		return "", "", err
	}
	fetch, ok := env.Transport.(transport.Fetcher)
	if !ok {
		return "", "", errors.New("a paired SSH hub is required to load a registered devstack project")
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	var info devstack.Registration
	if err := remote(ctx, env, request{Verb: "registered", Project: project}, &info); err != nil {
		return "", "", err
	}
	warnStale(env, info.Source, project)
	work, err := workspace(env, project, false)
	if err != nil {
		return "", "", err
	}
	dir, err := devstack.CachedProject(work, info.Digest)
	if errors.Is(err, os.ErrNotExist) {
		dir, err = downloadProject(ctx, fetch, work, info)
	}
	if err != nil {
		return "", "", fmt.Errorf("registered project %s: %w", project, err)
	}
	return filepath.Join(dir, "devstack.yml"), info.Digest, nil
}

func downloadProject(ctx context.Context, fetch transport.Fetcher, work string, info devstack.Registration) (string, error) {
	archive := filepath.ToSlash(info.Archive)
	if err := safe.Path("registered project archive", archive); err != nil {
		return "", err
	}
	f, err := os.CreateTemp("", "gitsi-registered-*.tar.gz")
	if err != nil {
		return "", err
	}
	defer os.Remove(f.Name())
	if err := f.Close(); err != nil {
		return "", err
	}
	if err := fetch.Fetch(ctx, archive, f.Name()); err != nil {
		return "", err
	}
	return devstack.CacheProject(work, info.Digest, f.Name())
}
