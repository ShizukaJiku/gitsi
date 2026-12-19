package repo

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	"github.com/ShizukaJiku/gitsi/internal/gitx"
	"github.com/ShizukaJiku/gitsi/internal/safe"
)

// longLivedRe recognizes the branches several people work on: rewriting them on origin would break everyone else's copy.
var longLivedRe = regexp.MustCompile(`^(main|master|trunk|dev|devel|develop|development|staging|production|release|release/.+)$`)

// target is the state of the remote, read from it at the start.
type target struct {
	remote, branch string
	def            string // the remote's default branch; "" when unknown
	base           string // branch the PR goes to; "" when the remote has no branches
	baseTip        string // commit of base
	tip            string // commit of the branch on the remote; "" when it is not there yet
}

// remoteOut runs a git command that talks to the target remote. Its failures are not classified as the hub's (gitx.Out does):
// the one that did not answer is the target.
func remoteOut(ctx context.Context, g *gitx.Git, args ...string) (string, error) {
	out, errOut, err := g.Run(ctx, g.Dir, args...)
	if err != nil {
		return "", fmt.Errorf("git %s: %w: %s", args[0], err, strings.TrimSpace(errOut))
	}
	return strings.TrimSpace(out), nil
}

// readTarget asks the remote for its branches and fetches the base and the branch. The tracking refs alone would not do: they may
// be old, or still name a branch deleted on the remote when its PR was merged.
func readTarget(ctx context.Context, g *gitx.Git, remote, branch, base string) (target, error) {
	t := target{remote: remote, branch: branch, base: base}
	out, err := remoteOut(ctx, g, "ls-remote", "--symref", remote, "HEAD", "refs/heads/*")
	if err != nil {
		return t, err
	}
	heads := map[string]bool{}
	for _, l := range strings.Split(out, "\n") {
		val, ref, ok := strings.Cut(strings.TrimSpace(l), "\t")
		if !ok {
			continue
		}
		if sym, isSym := strings.CutPrefix(val, "ref: refs/heads/"); isSym && ref == "HEAD" {
			t.def = sym
		} else if name, isHead := strings.CutPrefix(ref, "refs/heads/"); isHead {
			heads[name] = true
		}
	}
	if !heads[t.def] {
		t.def = ""
		for _, b := range []string{"main", "master"} {
			if heads[b] {
				t.def = b
				break
			}
		}
	}
	guessed := false // nobody chose the base
	if t.base == "" {
		if b := rememberedBase(ctx, g, remote, branch); heads[b] { // e.g. a release branch deleted since then does not count
			t.base = b
		}
	}
	switch {
	case len(heads) == 0:
		t.base = "" // an empty remote: the first push has nothing to compare with
		return t, nil
	case t.base == "" && t.def == "":
		return t, fmt.Errorf("'%s' does not say which its default branch is: choose the PR's with -base <branch>", remote)
	case t.base == "":
		t.base = t.def
		guessed = true
	case !heads[t.base]:
		return t, fmt.Errorf("the branch '%s' does not exist on '%s'", t.base, remote)
	}
	// Explicit refspecs: a single-branch clone does not fetch the rest by default.
	fetch := []string{"fetch", "--quiet", "--no-tags", remote}
	for b := range heads {
		if b == t.base || b == branch || guessed && longLivedRe.MatchString(b) {
			fetch = append(fetch, "+refs/heads/"+b+":refs/remotes/"+remote+"/"+b)
		}
	}
	if _, err := remoteOut(ctx, g, fetch...); err != nil {
		return t, err
	}
	if guessed && branch != t.base && !longLivedRe.MatchString(branch) {
		t.base = closestBase(ctx, g, t, heads)
	}
	if t.baseTip, err = g.Out(ctx, "rev-parse", "--verify", "refs/remotes/"+remote+"/"+t.base); err != nil {
		return t, err
	}
	if heads[branch] {
		if t.tip, err = g.Out(ctx, "rev-parse", "--verify", "refs/remotes/"+remote+"/"+branch); err != nil {
			return t, err
		}
	}
	return t, nil
}

// closestBase returns the shared branch the current one comes from: the one it has fewest commits over. With the default branch
// alone, a squash would take the commits of e.g. 'development' into the PR. A branch that already has everything does not count.
func closestBase(ctx context.Context, g *gitx.Git, t target, heads map[string]bool) string {
	count := func(b string) (n int) {
		out, err := g.Out(ctx, "rev-list", "--count", "HEAD", "^refs/remotes/"+t.remote+"/"+b)
		if err == nil {
			_, _ = fmt.Sscan(out, &n)
		}
		return n
	}
	best, least := t.base, count(t.base)
	for b := range heads {
		if b == t.base || !longLivedRe.MatchString(b) {
			continue
		}
		// On a tie the default branch wins, and then the first by name: map order must not decide.
		if n := count(b); n > 0 && (n < least || n == least && best != t.base && b < best) {
			best, least = b, n
		}
	}
	return best
}

// baseKey is the configuration key with the base of a branch.
func baseKey(branch string) string { return "branch." + branch + ".gitsi-base" }

// rememberedBase returns the base of the last publish of the branch, or "".
func rememberedBase(ctx context.Context, g *gitx.Git, remote, branch string) string {
	out, err := g.Out(ctx, "config", "--get", baseKey(branch))
	if f := strings.Fields(out); err == nil && len(f) == 2 && f[0] == remote && safe.Branch(f[1]) == nil {
		return f[1]
	}
	return ""
}
