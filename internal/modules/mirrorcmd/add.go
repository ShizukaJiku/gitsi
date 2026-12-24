package mirrorcmd

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"slices"
	"strings"

	"github.com/ShizukaJiku/gitsi/internal/bridge"
	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/module"
	"github.com/ShizukaJiku/gitsi/internal/prompt"
	"github.com/ShizukaJiku/gitsi/internal/safe"
)

const addUsage = "usage: gitsi mirror add <name> <origin-url> -branch <branch> [-branch <branch>...]   or   gitsi mirror add -list <file>"

func add(ctx context.Context, env *module.Env, args []string) error {
	fs := module.NewFlagSet("mirror add", env.Stderr)
	var branches branchList
	fs.Var(&branches, "branch", "origin branch to follow (repeat it for several)")
	list := fs.String("list", "", "file with one mirror per line: <name> <origin-url> <branch> [<branch>...]")
	yes := fs.Bool("yes", false, "with -list, do not ask for confirmation")
	pos, err := module.ParseInterleaved(fs, args)
	if err != nil {
		return err
	}
	var want []config.MirrorRepo
	switch {
	case *list != "" && len(pos) == 0 && len(branches) == 0:
		if want, err = readList(*list); err != nil {
			return err
		}
	case *list == "" && len(pos) == 2 && len(branches) > 0:
		want = []config.MirrorRepo{{Name: strings.TrimSuffix(pos[0], ".git"), URL: pos[1], Branches: branches}}
	default:
		return errors.New(addUsage)
	}
	// Everything is checked before anything is touched: one bad line in a list adds nothing.
	if _, err := merge(env.Config.Mirror, want); err != nil {
		return err
	}
	if *list != "" {
		fmt.Fprintln(env.Stdout, "These origin branches will be mirrored on the hub's bridge (refs/gitsi/mirror/...):")
		for _, r := range want {
			fmt.Fprintf(env.Stdout, "  %-20s %-50s %s\n", r.Name, r.URL, strings.Join(r.Branches, " "))
		}
		if !*yes && !prompt.Confirm(env.Stdin, env.Stdout, "Continue?") {
			fmt.Fprintln(env.Stdout, "Cancelled.")
			return nil
		}
	}

	release, err := lock(ctx, env)
	if err != nil {
		return err
	}
	defer release()
	lay, err := env.HubLayout(ctx)
	if err != nil {
		return err
	}
	if err := safe.Path("repos", lay.Repos); err != nil {
		return err
	}
	for i, r := range want {
		if err := prepare(ctx, env, lay.Repos, r); err != nil {
			if i > 0 { // keep what is already prepared: running the same command again goes on from here
				_ = register(env.Config, want[:i])
			}
			return fmt.Errorf("%s: %w (the %d before it were added; running the same command again goes on)", r.Name, err, i)
		}
	}
	if err := register(env.Config, want); err != nil {
		return err
	}
	names := make([]string, len(want))
	for i, r := range want {
		names[i] = r.Name
	}
	fmt.Fprintf(env.Stdout, "Added %d mirror(s). First cycle: gitsi mirror sync %s. To keep them up to date while watch runs: gitsi config set watch.mirror on\n", len(want), strings.Join(names, " "))
	return nil
}

// register adds the prepared repos to the configuration as it is on disk now: the preparation took network time, and another
// command may have saved meanwhile.
func register(cfg *config.Config, repos []config.MirrorRepo) error {
	return cfg.Update(func(c *config.Config) (err error) {
		c.Mirror, err = merge(c.Mirror, repos)
		return err
	})
}

// merge adds repos to the list: a repo already followed from the same origin gains the new branches; from another origin it is
// an error (a bridge repo mirrors one origin). The result is validated.
func merge(m config.Mirror, add []config.MirrorRepo) (config.Mirror, error) {
	out := config.Mirror{Repos: slices.Clone(m.Repos)}
	for _, r := range add {
		i := find(out, r.Name)
		if i < 0 {
			out.Repos = append(out.Repos, config.MirrorRepo{Name: r.Name, URL: r.URL, Branches: slices.Clone(r.Branches)})
			continue
		}
		cur := out.Repos[i]
		if originKey(cur.URL) != originKey(r.URL) {
			return m, fmt.Errorf("mirror %s already follows %s, and now it is asked to follow %s: to change its origin, run gitsi mirror rm %s and then this command again", cur.Name, cur.URL, r.URL, cur.Name)
		}
		cur.Branches = slices.Clone(cur.Branches)
		for _, b := range r.Branches {
			if !slices.ContainsFunc(cur.Branches, func(c string) bool { return strings.EqualFold(c, b) }) {
				cur.Branches = append(cur.Branches, b)
			}
		}
		out.Repos[i] = cur
	}
	if err := out.Validate(); err != nil {
		return m, err
	}
	return out, nil
}

// originKey is an origin URL without what does not change the repository it names: a final slash or .git, and the host's case.
func originKey(raw string) string {
	raw = strings.TrimSuffix(strings.TrimRight(raw, "/"), ".git")
	if u, err := url.Parse(raw); err == nil && u.Host != "" {
		u.Host = strings.ToLower(u.Host)
		return u.String()
	}
	host, path, _ := strings.Cut(raw, ":") // user@host:path
	at := strings.LastIndex(host, "@") + 1
	return host[:at] + strings.ToLower(host[at:]) + ":" + path
}

// prepare makes sure the bridge repo exists (creating it like share does) and seeds the local bare with the bridge's objects, so
// the first fetch from the origin only brings what the bridge lacks. A tip the bridge already mirrors becomes the local record,
// so the first push already has the right lease.
func prepare(ctx context.Context, env *module.Env, reposDir string, r config.MirrorRepo) error {
	var made bridge.EnsureResult
	if err := env.CallHub(ctx, bridge.EnsureOp, bridge.EnsureArgs{Name: r.Name, Branch: r.Branches[0]}, &made, nil); err != nil {
		return err
	}
	what := "reused"
	if made.Created {
		what = "created"
	}
	dir, err := localDir(r.Name)
	if err != nil {
		return err
	}
	if _, err := os.Stat(dir); err != nil {
		if _, err := newGit("").Out(ctx, "-c", "init.defaultRefFormat=files", "init", "--bare", "--quiet", dir); err != nil {
			return err
		}
	}
	g := newGit(dir)
	url := bridge.URL(env.Config, reposDir, r.Name)
	query := []string{"ls-remote", "--refs", url}
	seeds := map[string]string{}
	for _, branch := range r.Branches {
		head, mirror := "refs/heads/"+branch, bridgeRef(branch)
		query = append(query, head, mirror)
		seeds[head], seeds[mirror] = seedNS+"heads/"+branch, seedNS+"mirror/"+branch
	}
	listed, err := g.Out(ctx, query...)
	if err != nil {
		return fmt.Errorf("could not list selected bridge refs: %w", err)
	}
	fetch := []string{"fetch", "--no-tags", "--quiet", url}
	for line := range strings.SplitSeq(listed, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 2 && seeds[fields[1]] != "" {
			fetch = append(fetch, "+"+fields[1]+":"+seeds[fields[1]])
		}
	}
	if len(fetch) > 4 {
		if _, err := g.Out(ctx, fetch...); err != nil {
			return fmt.Errorf("could not bring selected bridge refs: %w", err)
		}
	}
	for _, b := range r.Branches {
		if sha := ref(ctx, g, seedNS+"mirror/"+b); sha != "" {
			if _, err := g.Out(ctx, "update-ref", pushedNS+b, sha); err != nil {
				return err
			}
		}
	}
	fmt.Fprintf(env.Stdout, "%-20s %s  [%s]  (bridge repo %s)\n", r.Name, r.URL, strings.Join(r.Branches, " "), what)
	return nil
}

// readList reads "<name> <origin-url> <branch> [<branch>...]" lines; blank lines and lines starting with # are skipped.
func readList(path string) ([]config.MirrorRepo, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var out []config.MirrorRepo
	for i, line := range strings.Split(string(b), "\n") {
		f := strings.Fields(line)
		if len(f) == 0 || strings.HasPrefix(f[0], "#") {
			continue
		}
		if len(f) < 3 {
			return nil, fmt.Errorf("%s:%d: expected <name> <origin-url> <branch> [<branch>...]", path, i+1)
		}
		out = append(out, config.MirrorRepo{Name: strings.TrimSuffix(f[0], ".git"), URL: f[1], Branches: f[2:]})
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%s: no mirror in the file", path)
	}
	if _, err := merge(config.Mirror{}, out); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return out, nil
}
