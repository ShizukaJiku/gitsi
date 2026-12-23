// Package bridge knows how the edge reaches the hub's bare repos (the bridge). It lives outside the modules so that every module
// that talks to the bridge (repo, mirror) shares one definition instead of depending on another module.
package bridge

import (
	"context"
	"os"
	"os/exec"
	"strings"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/gitx"
	"github.com/ShizukaJiku/gitsi/internal/procx"
)

// URL is the URL git uses to reach the hub's bare repo (it uses the ~/.ssh/config alias).
func URL(cfg *config.Config, reposDir, name string) string {
	return cfg.Hub.HostAlias() + ":" + strings.TrimRight(reposDir, "/") + "/" + name + ".git"
}

// EnsureOp is the hub operation that creates a bridge repo when it does not exist (docs/HUB-OPS.md). The repo module serves it;
// share and mirror call it by name, so neither imports the other.
const EnsureOp = "repo.ensure-bare"

// EnsureArgs are EnsureOp's arguments: the hub puts the repo in its own repos folder, never where a request says.
type EnsureArgs struct {
	Name   string `json:"name"`
	Branch string `json:"branch"` // HEAD of a new repo
}

// EnsureResult is EnsureOp's answer. A repeated request finds the repo and creates nothing: Created is false and Branches
// says what the bridge already holds.
type EnsureResult struct {
	Created  bool     `json:"created"`
	Branches []string `json:"branches,omitempty"`
	// Roots are the first commits of what the existing repo holds (all its refs, mirrors included): share compares them with
	// its own so that two unrelated projects with the same name never end up in one bridge repo.
	Roots []string `json:"roots,omitempty"`
}

// Create makes an empty bridge repo at bare, owned by this machine's user.
func Create(ctx context.Context, bare, branch string) error {
	if _, err := gitx.New("").Out(ctx, "init", "--bare", "--quiet", "-b", branch, bare); err != nil {
		return err
	}
	setOwner(ctx, bare)
	return nil
}

// setOwner hands the new repo to the hub's user: an administrator SSH session creates it owned by the Administrators group, and
// git then refuses it in the user's other sessions ("dubious ownership"). Best effort, as icacls /C: the repo already exists.
func setOwner(ctx context.Context, dir string) {
	if user := os.Getenv("USERNAME"); user != "" {
		_ = procx.Background(exec.CommandContext(ctx, "icacls", dir, "/setowner", user, "/T", "/C", "/Q")).Run()
	}
}
