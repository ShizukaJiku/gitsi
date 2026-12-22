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

// A push the hub did not confirm is not a healthy mirror in the state, which mirror ls shows on both machines.
func TestAnUnconfirmedMirrorIsRecordedAsFailed(t *testing.T) {
	r := newRig(t)
	r.origin("orders", "main")
	repo := config.MirrorRepo{Name: "orders", URL: "https://origin.test/orders.git", Branches: []string{"main"}}
	inner, pushed := newGit, false
	newGit = func(dir string) *gitx.Git {
		g := inner(dir)
		git := g.Run
		g.Run = func(ctx context.Context, d string, args ...string) (string, string, error) {
			if pushed && slices.Contains(args, "ls-remote") {
				return "", "", errors.New("exit status 128")
			}
			pushed = pushed || slices.Contains(args, "push")
			return git(ctx, d, args...)
		}
		return g
	}
	defer func() { newGit = inner }()
	if _, err := SyncSelection(t.Context(), r.env, []config.MirrorRepo{repo}); err == nil || !strings.Contains(err.Error(), "did not confirm") {
		t.Fatalf("%v", err)
	}
	if s := loadState().get("orders", "main"); s.Error == "" || s.Tip != "" {
		t.Errorf("the state says it is up to date: %+v", s)
	}
}
