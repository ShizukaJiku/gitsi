package mirrorcmd

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/gitx"
)

// The user of devstack up acts on the cause (an expired key, a hub that is down), so the message carries it.
func TestSelectedMirrorFailureSaysWhy(t *testing.T) {
	r := newRig(t)
	prev := newGit
	newGit = func(dir string) *gitx.Git {
		g := prev(dir)
		inner := g.Run
		g.Run = func(ctx context.Context, d string, args ...string) (string, string, error) {
			if slices.Contains(args, "ls-remote") {
				return "", "Permission denied (publickey)", errors.New("exit status 128")
			}
			return inner(ctx, d, args...)
		}
		return g
	}
	defer func() { newGit = prev }()
	repo := config.MirrorRepo{Name: "orders", URL: "https://origin.test/orders.git", Branches: []string{"main"}}
	_, _, err := syncSelected(context.Background(), r.env, r.repos, repo)
	if err == nil || !strings.Contains(err.Error(), "could not confirm mirror branch main") || !strings.Contains(err.Error(), "rejected this machine's key") {
		t.Fatalf("%v", err)
	}
}
