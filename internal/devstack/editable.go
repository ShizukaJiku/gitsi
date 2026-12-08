package devstack

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

func (e Engine) mirrorLocation(name string) (string, string) {
	return filepath.Join(e.Bridge, name+".git"), "refs/gitsi/mirror/" + e.Manifest.Repositories[name].Branch
}

type EditableCheckout struct {
	Path       string `json:"path"`
	Repository string `json:"repository"`
	Branch     string `json:"branch"`
	Commit     string `json:"commit"`
}

// CheckoutEditable creates a developer-owned repository from a hub mirror.
func (e Engine) CheckoutEditable(ctx context.Context, name, dest string) (EditableCheckout, error) {
	var result EditableCheckout
	repo, exists := e.Manifest.Repositories[name]
	if !exists || !namePattern.MatchString(name) || e.Manifest.Mode != "hub" || e.Bridge == "" {
		return result, errors.New("editable checkout requires a repository mirrored on the hub")
	}
	if dest == "" {
		dest = filepath.Join(e.Work, "worktrees", name)
	}
	dest, err := filepath.Abs(dest)
	if err != nil {
		return result, err
	}
	if _, err := os.Lstat(dest); err == nil {
		return result, fmt.Errorf("checkout path already exists: %s", dest)
	} else if !errors.Is(err, os.ErrNotExist) {
		return result, err
	}
	parent := filepath.Dir(dest)
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return result, err
	}
	stage, err := os.MkdirTemp(parent, ".gitsi-checkout-")
	if err != nil {
		return result, err
	}
	defer os.RemoveAll(stage)
	mirror, ref := e.mirrorLocation(name)
	git := func(args ...string) ([]byte, error) { return e.worktreeGit(ctx, stage, args...) }
	if _, err := git("init", "--quiet"); err != nil {
		return result, err
	}
	if _, err := git("fetch", "--quiet", "--no-tags", "--", mirror, ref); err != nil {
		return result, fmt.Errorf("%s: mirror branch %s is unavailable; sync the selection from the edge first", name, repo.Branch)
	}
	if _, err := git("switch", "--quiet", "--create", repo.Branch, "FETCH_HEAD"); err != nil {
		return result, err
	}
	if _, err := git("config", "--local", "gitsi.devstackRepo", name); err != nil {
		return result, err
	}
	raw, err := git("rev-parse", "--verify", "HEAD")
	if err != nil {
		return result, err
	}
	if err := os.Rename(stage, dest); err != nil {
		return result, err
	}
	return EditableCheckout{Path: dest, Repository: name, Branch: repo.Branch, Commit: strings.TrimSpace(string(raw))}, nil
}
