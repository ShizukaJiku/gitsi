package provision

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/fault"
	"github.com/ShizukaJiku/gitsi/internal/gitx"
	"github.com/ShizukaJiku/gitsi/internal/hubop"
	"github.com/ShizukaJiku/gitsi/internal/hubview"
	"github.com/ShizukaJiku/gitsi/internal/layout"
	"github.com/ShizukaJiku/gitsi/internal/machines"
	"github.com/ShizukaJiku/gitsi/internal/policy"
	"github.com/ShizukaJiku/gitsi/internal/proto"
)

// An edge follows the hub when it changes machine (docs/DECISIONS.md, D53). The machine that was the hub says where it is now; when
// it does not answer, the edge asks the reserves the hub introduced before (D52). Whoever says it, the edge changes only to a machine
// that presents the host key it was told, says it is the hub, and holds a later term than the one the edge knows.

// maxHops bounds a chain of "it is X now": each one has a later term, but a broken one must end.
const maxHops = 5

// greetHub greets hub and returns its layout and what it announces; a variable for tests. It leaves the cache alone: that is where the
// folders of the hub this edge had are read from (adopt).
var greetHub = func(ctx context.Context, hub config.Hub) (layout.Layout, hubview.Announced, error) {
	return (&hubview.Resolver{Transport: HubTransport(hub), Config: &config.Config{Hub: hub}, CachePath: os.DevNull}).Announce(ctx)
}

// LearnMandate notes the term of the hub this edge uses, so that an older answer is not followed later.
func LearnMandate(a hubview.Announced) {
	if a.Term > 0 {
		_, _ = machines.KeepMandate(machines.Mandate{Term: a.Term, Hub: machines.Machine{ID: a.ID}}) // the next greeting tries again
	}
}

// movedTo is the mandate err carries, when it is the answer of a machine that is no longer the hub.
func movedTo(err error) (machines.Mandate, bool) {
	var raw json.RawMessage
	var re *proto.RemoteError
	var oe *hubop.Error
	switch {
	case errors.As(err, &re):
		raw = re.Moved
	case errors.As(err, &oe):
		raw = oe.Moved
	}
	var m machines.Mandate
	return m, len(raw) > 0 && json.Unmarshal(raw, &m) == nil && m.Valid()
}

// silent says whether err is a hub that does not answer: only then the reserves are asked.
func silent(err error) bool {
	fe, ok := fault.As(err)
	return ok && (fe.Kind == fault.Unreachable || fe.Kind == fault.Timeout)
}

// FollowHub makes this edge use the hub's new machine when cause, a command's failure, says that it changed or that nobody answers.
// It returns the new hub's label, or "" when there is nothing to follow. cfg is brought up to date.
func FollowHub(ctx context.Context, cfg *config.Config, cause error) (string, error) {
	if cfg.Role != config.RoleEdge || cfg.Hub.Host == "" {
		return "", nil
	}
	known, err := machines.KnownMandate()
	if err != nil {
		return "", err
	}
	f := &follower{ctx: ctx, cfg: cfg, known: known}
	if m, ok := movedTo(cause); ok {
		if m.Term < known.Term || m.Term == known.Term && m.Hub.ID != known.Hub.ID {
			return "", fmt.Errorf("%s says that the hub is %s now, but that is older than what this machine knows: ignored", cfg.Hub.Host, m.Hub.Label())
		}
		return f.to(m, maxHops)
	}
	if !silent(cause) {
		return "", nil
	}
	reserves, err := machines.KnownReserves()
	if err != nil {
		return "", err
	}
	for _, r := range reserves {
		a, err := f.greet(r)
		if m, ok := movedTo(err); ok && m.Term > known.Term {
			return f.to(m, maxHops)
		}
		if err == nil && a.ID == r.ID && a.Term > known.Term {
			return f.adopt(machines.Mandate{Term: a.Term, Hub: r})
		}
	}
	return "", nil
}

type follower struct {
	ctx   context.Context
	cfg   *config.Config
	known machines.Mandate
	lay   layout.Layout // the last machine greeted
}

// asHub is m as this edge's hub: the login key, the alias git uses and the way through a tunnel stay this edge's own.
func (f *follower) asHub(m machines.Machine) config.Hub {
	h := config.Hub{Host: m.Reserve.Host, User: m.Reserve.User, Port: m.Reserve.Port, KeyFile: f.cfg.Hub.KeyFile, Alias: f.cfg.Hub.Alias,
		OS: "windows", TunnelHost: m.Reserve.TunnelHost, TunnelCommand: f.cfg.Hub.TunnelCommand} // only a Windows machine can be a reserve
	if h.Port == 22 {
		h.Port = 0
	}
	if h.TunnelHost != "" && h.TunnelCommand == "" {
		h.TunnelCommand = defaultTunnelCommand
	}
	return h
}

// greet checks m's host key, on its network or through its tunnel, and greets it. Without the key nothing is sent to it.
func (f *follower) greet(m machines.Machine) (hubview.Announced, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return hubview.Announced{}, err
	}
	hub, known := f.asHub(m), filepath.Join(home, ".ssh", "known_hosts")
	if _, err = VerifyHostKey(f.ctx, hostScanner, hub.Host, hub.Port, m.Reserve.HostKey, known); err != nil && hub.Tunneled() {
		// on another network its address may be somebody else's: the key decides, whichever way it is read
		_, err = VerifyHostKey(f.ctx, tunnelScanner(hub.TunnelHost, hub.TunnelCommand, hub.User), hub.Host, hub.Port, m.Reserve.HostKey, known)
	}
	if err != nil {
		return hubview.Announced{}, err
	}
	lay, a, err := greetHub(f.ctx, hub)
	f.lay = lay
	return a, err
}

// to goes where m says, as many hops as needed.
func (f *follower) to(m machines.Mandate, hops int) (string, error) {
	a, err := f.greet(m.Hub)
	if next, ok := movedTo(err); ok && next.Term > m.Term && hops > 1 {
		return f.to(next, hops-1)
	}
	if err == nil && (a.ID != m.Hub.ID || a.Term < m.Term) {
		err = errors.New("it does not say that it is the hub yet")
	}
	if err != nil {
		return "", fmt.Errorf("the hub is %s now, but this machine cannot use it yet: %w", m.Hub.Label(), err)
	}
	m.Term = a.Term
	return f.adopt(m)
}

// adopt leaves m's machine as this edge's hub.
func (f *follower) adopt(m machines.Mandate) (string, error) {
	before, after := f.cfg.Hub, f.asHub(m.Hub)
	was, knew := (&hubview.Resolver{Config: &config.Config{Hub: before}}).Cached()
	if self, err := machines.LocalID(); err != nil || self == m.Hub.ID {
		return "", err // this very machine: becoming the hub is not something an edge follows
	}
	err := f.cfg.Update(func(c *config.Config) error {
		if c.Role == config.RoleEdge && c.Hub.SameHub(before) { // otherwise another gitsi process, or the user, changed it meanwhile
			c.Hub = after
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	if !f.cfg.Hub.SameHub(after) {
		return "", nil
	}
	if _, err := machines.KeepMandate(m); err != nil {
		return "", err
	}
	_ = policy.Audit(f.cfg.Policy, "hub.follow", fmt.Sprintf("%s@%s term %d", after.User, after.Host, m.Term))
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	if err := writeSSHConfig(filepath.Join(home, ".ssh"), f.cfg); err != nil {
		return m.Hub.Label(), fmt.Errorf("git still goes to the previous hub: %w", err)
	}
	if knew {
		if err := redirectRemotes(f.ctx, gitx.New(""), after.HostAlias(), was.Repos, f.lay.Repos); err != nil {
			return m.Hub.Label(), fmt.Errorf("the git remotes of the clones could not be redirected (in each one: gitsi share): %w", err)
		}
	}
	return m.Hub.Label(), nil
}

// redirectRemotes makes every clone of this user that points to a repo in from, on the hub, use the one in to. The clones are not
// known, so it is a rule of git's own (url.<base>.insteadOf) in the user's configuration, one for each folder the hub had before.
func redirectRemotes(ctx context.Context, g *gitx.Git, alias, from, to string) error {
	base := func(repos string) string { return alias + ":" + strings.TrimRight(repos, "/") + "/" }
	olds := []string{base(from)}
	// the rules of earlier changes: they must lead to the hub of now, not to a hub that was
	out, _ := g.Out(ctx, "config", "--global", "--get-regexp", `^url\.`+regexp.QuoteMeta(alias+":")+`.*\.insteadof$`) // it fails when there is none
	for line := range strings.Lines(out) {
		key, old, ok := strings.Cut(strings.TrimSpace(line), ".insteadof ")
		if !ok {
			continue
		}
		olds = union(olds, old)
		if _, err := g.Out(ctx, "config", "--global", "--unset-all", key+".insteadof"); err != nil && !strings.Contains(err.Error(), "exit status 5") {
			return err // 5: already gone, this base had several rules
		}
	}
	for _, old := range olds {
		if old == base(to) {
			continue
		}
		if _, err := g.Out(ctx, "config", "--global", "--add", "url."+base(to)+".insteadOf", old); err != nil {
			return err
		}
	}
	return nil
}
