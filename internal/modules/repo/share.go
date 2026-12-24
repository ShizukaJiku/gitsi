package repo

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/ShizukaJiku/gitsi/internal/bridge"
	"github.com/ShizukaJiku/gitsi/internal/gitx"
	"github.com/ShizukaJiku/gitsi/internal/hubop"
	"github.com/ShizukaJiku/gitsi/internal/module"
	"github.com/ShizukaJiku/gitsi/internal/policy"
	"github.com/ShizukaJiku/gitsi/internal/prompt"
	"github.com/ShizukaJiku/gitsi/internal/safe"
)

func share(ctx context.Context, env *module.Env, args []string) error {
	cfg := env.Config
	fs := module.NewFlagSet("share", env.Stderr)
	name := fs.String("name", "", "repo name on the hub (default: the folder's)")
	branch := fs.String("branch", "", "main branch (default: the current one)")
	remote := fs.String("remote", cfg.RemoteName, "name of the local remote")
	yes := fs.Bool("yes", false, "do not ask for confirmation")
	noPush := fs.Bool("no-push", false, "create the repo and the remote without pushing")
	if arg, err := parseName(fs, args, 1); err != nil {
		return err
	} else if arg != "" && *name != "" && arg != *name {
		return fmt.Errorf("two names: %s and %s", arg, *name)
	} else if arg != "" {
		*name = arg
	}
	// after the options: -h answers without connecting
	lay, err := env.HubLayout(ctx) // the hub decides where the repos live; the edge asks it
	if err != nil {
		return err
	}

	g := gitx.New("")
	root, err := g.Root(ctx)
	if err != nil {
		return errors.New("this folder is not a Git repository")
	}
	g.Dir = root

	if *name == "" {
		*name = filepath.Base(root)
	}
	*name = strings.TrimSuffix(*name, ".git")
	if *branch == "" {
		if *branch = g.Branch(ctx); *branch == "" {
			return errors.New("HEAD is not on a branch (detached, or a rebase in progress): say which is the main one with -branch")
		}
	}
	for _, check := range []error{
		safe.Name("repo name", *name), safe.Branch(*branch), safe.Name("remote", *remote), safe.Path("repos", lay.Repos),
	} {
		if check != nil {
			return check
		}
	}
	bare := strings.TrimRight(lay.Repos, "/") + "/" + *name + ".git"

	fmt.Fprintf(env.Stdout, "\nThis WHOLE repo (all its history) will be copied to the hub: %s\n  Local repo: %s\n  Branch:     %s\n", bare, root, *branch)
	if !*yes && !prompt.Confirm(env.Stdin, env.Stdout, "Continue?") {
		fmt.Fprintln(env.Stdout, "Cancelled.")
		return nil
	}

	fmt.Fprintln(env.Stdout, "Preparing the repo on the hub...")
	// idempotent: a share repeated after a cut finds the repo and says what it holds
	var made bridge.EnsureResult
	if err := env.CallHub(ctx, bridge.EnsureOp, bridge.EnsureArgs{Name: *name, Branch: *branch}, &made, nil); err != nil {
		return err
	}
	if len(made.Roots) > 0 {
		mine, _ := g.Out(ctx, "rev-list", "--max-parents=0", "--all")
		if !slices.ContainsFunc(strings.Fields(mine), func(r string) bool { return slices.Contains(made.Roots, r) }) {
			if shallow, _ := g.Out(ctx, "rev-parse", "--is-shallow-repository"); shallow == "true" {
				return fmt.Errorf("the hub already has %s, and this clone does not have the whole history to tell whether it is the same project; "+
					"nothing was changed: run 'git fetch --unshallow' and share again", bare)
			}
			return fmt.Errorf("the hub already has %s with branches %s, from another project (no history in common with this repo); "+
				"nothing was changed: share it under another name with 'gitsi share -name <other-name>'", bare, strings.Join(made.Branches, ", "))
		}
	}
	onHub := "the repo " + bare + " already existed"
	switch {
	case made.Created:
		onHub = "the repo " + bare + " was created"
		fmt.Fprintln(env.Stdout, "Repo created on the hub.")
	case len(made.Branches) > 0:
		fmt.Fprintf(env.Stdout, "The repo already existed on the hub (branches: %s); it is reused.\n", strings.Join(made.Branches, ", "))
	default:
		fmt.Fprintln(env.Stdout, "The repo already existed on the hub, without branches; it is reused.")
	}
	// a failure from here on leaves effects on both machines: say which, and that the same share goes on from them
	left := func(err error, here string) error {
		return fmt.Errorf("%w (on the hub, %s; here, %s; running the same share again goes on)", err, onHub, here)
	}

	url := bridge.URL(cfg, lay.Repos, *name)
	if err := g.SetRemote(ctx, *remote, url); err != nil {
		return left(err, "nothing changed")
	}
	fmt.Fprintf(env.Stdout, "Remote '%s' -> %s\n", *remote, url)
	remember(ctx, g, root, *remote)
	_ = policy.Audit(cfg.Policy, "share", *name)

	if *noPush {
		fmt.Fprintln(env.Stdout, "Push skipped (-no-push).")
		return nil
	}
	// No -u: branches keep tracking origin and a plain 'git push' does not go to the hub.
	if err := g.Passthrough(ctx, env.Stdout, env.Stderr, "push", *remote, "--all"); err != nil {
		return left(fmt.Errorf("could not push to the hub: %w", err), fmt.Sprintf("the remote '%s' points to it", *remote))
	}
	if err := g.Passthrough(ctx, env.Stdout, env.Stderr, "push", *remote, "--tags"); err != nil {
		return left(fmt.Errorf("the branches are on the hub, but not every tag: %w", err), fmt.Sprintf("the remote '%s' points to it", *remote))
	}
	fmt.Fprintf(env.Stdout, "\nDone. On the hub run:  gitsi repo get %s\n", *name)
	return nil
}

// hubEnsureBare is repo.ensure-bare on the hub (share and mirror add call it): it creates <repos>/<name>.git with HEAD on the
// branch (a clone then never finds "remote HEAD refers to nonexistent ref"), or reports the branches of the one that exists.
func hubEnsureBare(ctx context.Context, env *module.Env, raw json.RawMessage, _ func(hubop.Event)) (any, error) {
	var a bridge.EnsureArgs
	if err := hubop.Args(raw, &a); err != nil {
		return nil, err
	}
	if err := errors.Join(safe.Name("repo name", a.Name), safe.Branch(a.Branch)); err != nil {
		return nil, &hubop.Error{Code: hubop.CodeInvalid, Message: err.Error()}
	}
	lay, err := env.HubLayout(ctx)
	if err != nil {
		return nil, err
	}
	bare := filepath.Join(filepath.FromSlash(lay.Repos), a.Name+".git")
	g := gitx.New("")
	if _, err := os.Stat(filepath.Join(bare, "HEAD")); err == nil {
		// safe.directory: a repo an administrator session created may belong to the Administrators group
		out, err := g.Out(ctx, "-c", "safe.directory=*", "--git-dir", bare, "for-each-ref", "--format=%(refname:short)", "refs/heads")
		if err != nil {
			return nil, err
		}
		roots, _ := g.Out(ctx, "-c", "safe.directory=*", "--git-dir", bare, "rev-list", "--max-parents=0", "--all")
		return bridge.EnsureResult{Branches: strings.Fields(out), Roots: strings.Fields(roots)}, nil
	}
	if err := bridge.Create(ctx, bare, a.Branch); err != nil {
		return nil, err
	}
	return bridge.EnsureResult{Created: true}, nil
}
