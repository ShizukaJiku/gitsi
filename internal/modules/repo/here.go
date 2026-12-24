package repo

import (
	"context"
	"fmt"
	"path/filepath"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/gitx"
	"github.com/ShizukaJiku/gitsi/internal/module"
)

// hereData is the repo's row of `gitsi status` as data.
type hereData struct {
	Name   string `json:"name"`
	Branch string `json:"branch"`
	OnHub  bool   `json:"on_hub"` // the branch is on the bridge
	Ahead  int    `json:"ahead"`
	Behind int    `json:"behind"`
	Stale  bool   `json:"stale,omitempty"` // the hub did not answer: the counts are from the last fetch
}

// Here summarizes the current folder's repo against the bridge, for `gitsi status`: it fetches from the hub (it only updates the
// remote branches, not the local one) and counts what is left to send or receive. When it cannot fetch, it compares with the
// last fetch and says so.
func Here(ctx context.Context, env *module.Env) (string, any, error) {
	g := gitx.New("")
	root, err := g.Root(ctx)
	if err != nil {
		return "this folder is not a Git repo", nil, nil
	}
	g.Dir = root
	br := g.Branch(ctx)
	if br == "" {
		return filepath.Base(root) + " (detached HEAD)", hereData{Name: filepath.Base(root)}, nil
	}
	head := fmt.Sprintf("%s (%s)", filepath.Base(root), br)
	rn := bridgeRemote(ctx, g, env.Config)
	data := hereData{Name: filepath.Base(root), Branch: br}
	if rn == "" {
		if env.Config.Role == config.RoleHub {
			return head + ": not a clone of a repo of the hub (gitsi repo get)", data, nil
		}
		return head + ": not on the hub (gitsi share)", data, nil
	}
	stale := ""
	if _, err := g.Out(ctx, "fetch", "--quiet", rn); err != nil {
		stale = " (not fetched: the hub did not answer)"
	}
	ahead, behind, ok := g.AheadBehind(ctx, br, rn)
	data.OnHub, data.Ahead, data.Behind, data.Stale = ok, ahead, behind, stale != ""
	switch {
	case !ok:
		return head + ": the branch is not on the hub (gitsi sync)" + stale, data, nil
	case ahead == 0 && behind == 0:
		return head + ": up to date with the hub" + stale, data, nil
	}
	return fmt.Sprintf("%s: %d to send, %d to receive (gitsi sync)%s", head, ahead, behind, stale), data, nil
}
