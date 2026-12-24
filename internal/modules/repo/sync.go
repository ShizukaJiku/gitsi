package repo

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/gitx"
	"github.com/ShizukaJiku/gitsi/internal/module"
	"github.com/ShizukaJiku/gitsi/internal/prompt"
	"github.com/ShizukaJiku/gitsi/internal/safe"
)

// syncRemote is the remote sync uses when none is given: the bridge's. On the hub the working clone's origin is the bridge too.
// Elsewhere origin is the target repo (GitHub): falling back to it would push a branch there, shared ones included, bypassing
// everything publish guards, so it is used only when it is a folder of the hub, or its URL goes through the hub's alias, as in a clone
// of the bridge's.
func syncRemote(ctx context.Context, g *gitx.Git, cfg *config.Config) (string, error) {
	if g.HasRemote(ctx, cfg.RemoteName) {
		return cfg.RemoteName, nil
	}
	if g.HasRemote(ctx, "origin") {
		url, _ := g.Out(ctx, "remote", "get-url", "origin")
		if cfg.Role == config.RoleHub {
			if isFolder(url) {
				return "origin", nil
			}
			return "", errors.New("the origin of this repo is not on the hub, and sync never pushes to the target repo on its own: use 'gitsi publish', " +
				"or 'gitsi sync -remote origin' if you do mean to push this branch there. A clone of the hub's repo: gitsi repo get")
		}
		if isBridgeURL(url, cfg.Hub.HostAlias()) {
			return "origin", nil
		}
		return "", errors.New("this repo is not shared with the hub: its origin is the target repo, and sync never pushes there " +
			"on its own. Run 'gitsi share' to share it, or 'gitsi sync -remote origin' if you do mean to push this branch to origin")
	}
	if cfg.Role == config.RoleHub {
		return "", fmt.Errorf("there is no '%s' or 'origin' remote: use 'gitsi repo get'", cfg.RemoteName)
	}
	return "", fmt.Errorf("there is no '%s' remote: this repo is not shared with the hub; run 'gitsi share'", cfg.RemoteName)
}

// isFolder reports whether a remote's URL is a folder of this machine: git reads "x:y" as a host and its path, except a drive.
func isFolder(url string) bool {
	host, _, colon := strings.Cut(url, ":")
	return url != "" && (!colon || strings.ContainsAny(host, "/\\") || filepath.VolumeName(url) != "" || strings.HasPrefix(url, "file://"))
}

// bridgeRemote is the remote of the folder that reaches the bridge, "" when there is none.
func bridgeRemote(ctx context.Context, g *gitx.Git, cfg *config.Config) string {
	name, _ := syncRemote(ctx, g, cfg)
	return name
}

// out runs a git command that talks to a remote: only the failures of the bridge are the hub's.
func out(ctx context.Context, g *gitx.Git, isBridge bool, args ...string) (string, error) {
	if isBridge {
		return g.Out(ctx, args...)
	}
	return remoteOut(ctx, g, args...)
}

// isBridgeURL reports whether a remote URL reaches the hub through its SSH alias (alias:path or ssh://[user@]alias/path).
func isBridgeURL(url, alias string) bool {
	if rest, ok := strings.CutPrefix(url, "ssh://"); ok {
		if _, after, found := strings.Cut(rest, "@"); found {
			rest = after
		}
		host, _, _ := strings.Cut(rest, "/")
		host, _, _ = strings.Cut(host, ":")
		return strings.EqualFold(host, alias)
	}
	host, _, found := strings.Cut(url, ":")
	return found && strings.EqualFold(host, alias)
}

// syncCmd pulls and pushes the current branch against the bridge. It fast-forwards; when the branches diverge it goes on only if
// nobody loses work unseen: the edge replaces on the bridge what it had already seen (it asks when the hub has new commits), and
// the hub adopts a branch the edge replaced.
func syncCmd(ctx context.Context, env *module.Env, args []string) error {
	fs := module.NewFlagSet("sync", env.Stderr)
	remote := fs.String("remote", "", "remote to use (default: the bridge's; on the hub, origin when there is no other)")
	if _, err := parseName(fs, args, 0); err != nil {
		return err
	}
	isHub := env.Config.Role == config.RoleHub

	g := gitx.New("")
	root, err := g.Root(ctx)
	if err != nil {
		return errors.New("this folder is not a Git repository")
	}
	g.Dir = root

	rn := *remote
	if rn == "" {
		if rn, err = syncRemote(ctx, g, env.Config); err != nil {
			return err
		}
	}
	if err := safe.Name("remote", rn); err != nil {
		return err
	}
	isBridge := rn == bridgeRemote(ctx, g, env.Config)
	if isBridge {
		remember(ctx, g, root, rn) // a folder synced with the bridge shows in the tray's Repos
	}
	br, err := g.Out(ctx, "branch", "--show-current")
	if err != nil {
		return err
	}
	if br == "" { // CurrentBranch would answer "main"
		return errors.New("HEAD is not on a branch (detached, or a rebase in progress): finish the rebase or switch to the branch to sync")
	}
	if st, _ := g.Out(ctx, "status", "--porcelain"); st != "" {
		fmt.Fprintln(env.Stderr, "Warning: there are uncommitted changes; they do not travel until you commit them.")
	}

	if isHub && isBridge && rn == "origin" {
		ensureMirrorRefspec(ctx, g, rn) // a clone made before the mirrors existed gains it here
	}
	track := "refs/remotes/" + rn + "/" + br
	before, _ := g.Out(ctx, "rev-parse", "--verify", "--quiet", track)
	if _, err := out(ctx, g, isBridge, "fetch", rn); err != nil {
		return err
	}
	if g.HasRef(ctx, track) && g.HasCommits(ctx) {
		tip, err := g.Out(ctx, "rev-parse", "--verify", track)
		if err != nil {
			return err
		}
		inHere, inThere := isAncestor(ctx, g, tip, "HEAD"), isAncestor(ctx, g, "HEAD", tip)
		dropped, own := false, []string(nil)
		if isHub && !inThere {
			if dropped, own, err = droppedByEdge(ctx, g, tip, append(reflog(ctx, g, track), before)); err != nil {
				return err
			}
		}
		switch {
		case dropped && len(own) > 0:
			return fmt.Errorf("the edge replaced the branch, and this clone has %d commit(s) that never reached the bridge. To keep them over the edge's version: 'git reset --keep %s/%s', then 'git cherry-pick %s', and run sync again",
				len(own), rn, br, strings.Join(own, " "))
		case dropped:
			// Everything here had been on the bridge: there is nothing of the hub's own to lose.
			if _, err := g.Out(ctx, "reset", "--keep", tip); err != nil { // --keep refuses to overwrite uncommitted changes
				return fmt.Errorf("the edge replaced the branch, but there are uncommitted changes in the same files: commit or stash them and run sync again: %w", err)
			}
			fmt.Fprintln(env.Stdout, "The edge replaced the branch: this clone now has its version.")
		case inHere: // up to date, or only to send
		case inThere:
			if _, err := g.Out(ctx, "merge", "--ff-only", track); err != nil {
				return fmt.Errorf("could not bring the changes from %s (uncommitted changes in the same files? commit or stash them): %w", rn, err)
			}
		case !isHub && rn == env.Config.RemoteName && allIn(ctx, g, tip, reflog(ctx, g, "refs/heads/"+br)):
			// The local branch contained everything the hub has and was rewritten afterwards (amend, rebase).
			return replaceBridge(ctx, env, g, rn, br, tip, false)
		default:
			if !isHub && rn == env.Config.RemoteName {
				return replaceBridge(ctx, env, g, rn, br, tip, true)
			}
			return divergence(ctx, g, rn, br, tip)
		}
	}
	// No -u: the branch's upstream does not change.
	if _, err := out(ctx, g, isBridge, "push", rn, "HEAD:refs/heads/"+br); err != nil {
		return err
	}
	fmt.Fprintf(env.Stdout, "Synced: %s  <->  %s\n", br, rn)
	return nil
}

// replaceBridge makes the bridge's branch equal to the local one. What it replaces stays on the bridge in a hidden ref (one per
// branch), and the push is conditioned to the commit that was shown: newer work from the hub is never overwritten unseen.
func replaceBridge(ctx context.Context, env *module.Env, g *gitx.Git, rn, br, tip string, ask bool) error {
	own, err := newThere(ctx, g, tip)
	if err != nil {
		return err
	}
	fmt.Fprintf(env.Stdout, "%s/%s has %d commit(s) that are not in this branch", rn, br, len(own))
	fmt.Fprintf(env.Stdout, " (%s)\n", strings.Join((&publication{g: g}).authors(ctx, own), ", "))
	for i, c := range own {
		if i == 10 {
			fmt.Fprintf(env.Stdout, "  ... and %d more\n", len(own)-i)
			break
		}
		if l, err := g.Out(ctx, "show", "-s", "--no-show-signature", "--format=%h %s", c, "--"); err == nil {
			fmt.Fprintln(env.Stdout, "  "+printable(l))
		}
	}
	if ask && !prompt.Confirm(env.Stdin, env.Stdout, "The hub has new work. Replace the hub's branch with this one?") {
		return divergence(ctx, g, rn, br, tip)
	}
	ref := "refs/heads/" + br
	backup := "refs/gitsi/replaced/" + br + "/tip" // "/tip": branches "a" and, later, "a/b" can both have one
	if _, err := g.Out(ctx, "push", "--atomic", "--force-with-lease="+ref+":"+tip, rn, "+"+tip+":"+backup, "HEAD:"+ref); err != nil {
		return fmt.Errorf("the bridge did not change (if the hub pushed in the meantime, run sync again): %w", err)
	}
	fmt.Fprintf(env.Stdout, "Synced: %s  ->  %s (the previous version can be recovered with: git fetch %s %s)\n", br, rn, rn, backup)
	fmt.Fprintln(env.Stdout, "On the hub run:  gitsi sync")
	return nil
}

// divergence explains why sync stopped and the ways out.
func divergence(ctx context.Context, g *gitx.Git, rn, br, tip string) error {
	if _, ok := sincePublish(ctx, g, br, rn); ok {
		return fmt.Errorf("'%s' was published on %s as one commit: use 'gitsi publish' to send what is new", br, rn)
	}
	own, err := newThere(ctx, g, tip)
	if err != nil {
		return err
	}
	who := strings.Join((&publication{g: g}).authors(ctx, own), ", ")
	return fmt.Errorf("the branches diverge: %s has %d commit(s) that are not here (%s), and this branch has others. Combine them with 'git pull --no-rebase %s %s' and run sync again",
		rn, len(own), who, rn, br)
}

// newThere lists the commits of tip that the current branch does not have.
func newThere(ctx context.Context, g *gitx.Git, tip string) ([]string, error) {
	return (&publication{g: g}).lines(ctx, "rev-list", tip, "^HEAD")
}

// droppedByEdge reports whether this branch still has commits that were on the bridge and are not there anymore (pushing would
// bring back what the edge replaced), and lists the commits here that never were on the bridge, oldest first. seen are the commits
// the bridge's branch has had.
func droppedByEdge(ctx context.Context, g *gitx.Git, tip string, seen []string) (dropped bool, own []string, err error) {
	git := &publication{g: g}
	all, err := git.lines(ctx, "rev-list", "HEAD", "^"+tip)
	if err != nil {
		return false, nil, err
	}
	args := []string{"rev-list", "--ignore-missing", "--reverse", "--topo-order", "--abbrev-commit", "HEAD", "^" + tip}
	for _, s := range seen {
		if s != "" {
			args = append(args, "^"+s)
		}
	}
	own, err = git.lines(ctx, args...)
	return len(own) < len(all), own, err
}

// reflog returns the last commits the reference has pointed to on this machine. It reads the file: 'git log -g' hides what the
// reference pointed to before its first entry, which after a clone is exactly the bridge's version the clone started from.
func reflog(ctx context.Context, g *gitx.Git, ref string) []string {
	path, err := g.Out(ctx, "rev-parse", "--git-path", "logs/"+ref)
	if err != nil {
		return nil
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(g.Dir, path)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	entries := strings.Split(strings.TrimSpace(string(b)), "\n")
	entries = entries[max(0, len(entries)-200):] // they go in a command line
	var ids []string
	seen := map[string]bool{}
	for _, e := range entries {
		f := strings.Fields(e) // "<old> <new> name <email> ..."
		for _, id := range f[:min(2, len(f))] {
			if !seen[id] && strings.Trim(id, "0") != "" {
				seen[id] = true
				ids = append(ids, id)
			}
		}
	}
	return ids
}

// allIn reports whether everything in commit is contained in some of the others. Without proof the answer is no.
func allIn(ctx context.Context, g *gitx.Git, commit string, others []string) bool {
	args := []string{"rev-list", "--ignore-missing", "--count", commit}
	for _, o := range others {
		if o != "" {
			args = append(args, "^"+o)
		}
	}
	if len(args) == 4 {
		return false
	}
	out, err := g.Out(ctx, args...)
	return err == nil && out == "0"
}
