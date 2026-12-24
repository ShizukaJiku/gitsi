package devstack

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/ident"
	"github.com/ShizukaJiku/gitsi/internal/progress"
)

// MaxPatch caps the uncommitted changes an edge may send to be built on the hub.
const MaxPatch = 32 << 20

// patchRetention is how long a patched tree is kept after its last preparation. A deployed build never depends on it: the
// build reads a snapshot of the tree.
const patchRetention = 7 * 24 * time.Hour

// appliedEngine returns e with the manifest of the applied selection, as Develop reads it.
func (e Engine) appliedEngine() (Engine, error) {
	s, err := e.Status()
	if err != nil {
		return e, err
	}
	if s.Applied == nil {
		return e, errors.New("apply the devstack before deploying an individual service")
	}
	baseline, err := e.appliedSources(s)
	if err != nil {
		return e, err
	}
	e.Manifest, e.Env, e.Source = baseline.Manifest, s.Applied.Environment, s.Source
	return e, nil
}

func (e Engine) mirrored(repo string) (Repository, error) {
	r, ok := e.Manifest.Repositories[repo]
	if !ok || !namePattern.MatchString(repo) || e.Bridge == "" {
		return r, fmt.Errorf("%s is not a repository mirrored on the hub", repo)
	}
	return r, nil
}

// MirrorHead returns the branch the applied selection follows for repo and the commit the hub's mirror has for it.
func (e Engine) MirrorHead(ctx context.Context, repo string) (branch, commit string, err error) {
	if e, err = e.appliedEngine(); err != nil {
		return "", "", err
	}
	r, err := e.mirrored(repo)
	if err != nil {
		return "", "", err
	}
	dir, ref := e.mirrorLocation(repo)
	out, err := e.worktreeGit(ctx, dir, "rev-parse", "--verify", ref+"^{commit}")
	if err != nil {
		return "", "", fmt.Errorf("%s: mirror branch %s is unavailable; sync the selection from the edge first", repo, r.Branch)
	}
	return r.Branch, strings.TrimSpace(string(out)), nil
}

// MirrorBase returns the first of commits, an edge's history from the newest, that the hub's mirror of repo has in its branch
// ("" when none is).
func (e Engine) MirrorBase(ctx context.Context, repo string, commits []string) (string, error) {
	e, err := e.appliedEngine()
	if err != nil {
		return "", err
	}
	if _, err := e.mirrored(repo); err != nil {
		return "", err
	}
	dir, ref := e.mirrorLocation(repo)
	out, err := e.worktreeGit(ctx, dir, "rev-list", ref)
	if err != nil {
		return "", err
	}
	has := map[string]bool{}
	for commit := range strings.FieldsSeq(string(out)) {
		has[commit] = true
	}
	for _, commit := range commits {
		if has[commit] {
			return commit, nil
		}
	}
	return "", nil
}

// PatchedTree recreates, under the workspace, the tree of repo as the hub's mirror has it at base with the edge's uncommitted
// changes (a git diff, possibly empty) applied, and returns its directory. Nothing outside the workspace is touched, and the
// previous tree of that edge and repository is replaced.
func (e Engine) PatchedTree(ctx context.Context, edge, repo, base string, patch []byte) (string, error) {
	e, err := e.appliedEngine()
	if err != nil {
		return "", err
	}
	return e.patchedTree(ctx, edge, repo, base, patch)
}

func (e Engine) patchedTree(ctx context.Context, edge, repo, base string, patch []byte) (string, error) {
	if !ident.Named(edge) || !commitPattern.MatchString(base) || len(patch) > MaxPatch {
		return "", errors.New("invalid patch request")
	}
	r, err := e.mirrored(repo)
	if err != nil {
		return "", err
	}
	parent := filepath.Join(e.Work, "patches", edge)
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return "", err
	}
	stage, err := os.MkdirTemp(parent, ".stage-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(stage)
	git := func(args ...string) ([]byte, error) { return e.worktreeGit(ctx, stage, args...) }
	mirror, ref := e.mirrorLocation(repo)
	for _, args := range [][]string{{"init", "--quiet"}, {"config", "--local", "core.autocrlf", "false"}} {
		if _, err := git(args...); err != nil {
			return "", err
		}
	}
	if _, err := git("fetch", "--quiet", "--no-tags", "--", mirror, ref); err != nil {
		return "", fmt.Errorf("%s: mirror branch %s is unavailable; sync the selection from the edge first", repo, r.Branch)
	}
	if _, err := git("cat-file", "-e", base+"^{commit}"); err != nil {
		return "", fmt.Errorf("commit %s is not in the hub's mirror of %s: rebase onto origin/%s or push it, then sync", progress.ShortCommit(base), r.Branch, r.Branch)
	}
	if _, err := git("switch", "--quiet", "--create", r.Branch, base); err != nil {
		return "", err
	}
	if _, err := git("config", "--local", "gitsi.devstackRepo", repo); err != nil {
		return "", err
	}
	if len(bytes.TrimSpace(patch)) > 0 {
		for _, args := range [][]string{{"apply", "--check", "--binary", "--whitespace=nowarn"}, {"apply", "--binary", "--whitespace=nowarn"}} {
			if _, err := e.Run(ctx, stage, map[string]string{"GIT_TERMINAL_PROMPT": "0"}, bytes.NewReader(patch), gitCommand(args...)...); err != nil {
				return "", fmt.Errorf("your uncommitted changes do not apply on %s of %s (rebase onto origin/%s): %w", progress.ShortCommit(base), r.Branch, r.Branch, err)
			}
		}
	}
	dest := filepath.Join(parent, repo)
	if err := os.RemoveAll(dest); err != nil {
		return "", err
	}
	if err := os.Rename(stage, dest); err != nil {
		return "", err
	}
	return dest, nil
}

// prunePatches removes the patched trees nobody prepared recently.
func (e Engine) prunePatches() {
	root := filepath.Join(e.Work, "patches")
	edges, _ := os.ReadDir(root)
	for _, edge := range edges {
		repos, _ := os.ReadDir(filepath.Join(root, edge.Name()))
		for _, repo := range repos {
			if info, err := repo.Info(); err == nil && time.Since(info.ModTime()) > patchRetention {
				_ = os.RemoveAll(filepath.Join(root, edge.Name(), repo.Name()))
			}
		}
		_ = os.Remove(filepath.Join(root, edge.Name())) // only succeeds when empty
	}
}
