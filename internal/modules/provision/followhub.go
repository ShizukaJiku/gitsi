package provision

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/fault"
	"github.com/ShizukaJiku/gitsi/internal/fsx"
	"github.com/ShizukaJiku/gitsi/internal/gitx"
	"github.com/ShizukaJiku/gitsi/internal/hubop"
	"github.com/ShizukaJiku/gitsi/internal/hubssh"
	"github.com/ShizukaJiku/gitsi/internal/hubview"
	"github.com/ShizukaJiku/gitsi/internal/layout"
	"github.com/ShizukaJiku/gitsi/internal/machines"
	"github.com/ShizukaJiku/gitsi/internal/module"
	"github.com/ShizukaJiku/gitsi/internal/policy"
	"github.com/ShizukaJiku/gitsi/internal/proto"
	"github.com/ShizukaJiku/gitsi/internal/transport"
	"time"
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

// learnPaired is LearnMandate for hub, just paired by hand. It notes also how to reach it: this machine may have been the hub, and the
// edges that still use it ask it where the hub is.
func learnPaired(hub config.Hub) func(hubview.Announced) {
	return func(a hubview.Announced) {
		home, err := os.UserHomeDir()
		m := machines.Mandate{Term: a.Term, Hub: machines.Machine{ID: a.ID, Name: hub.User + "@" + hub.Host, Reserve: hubAsReserve(hub, home)}}
		if err != nil || !m.Valid() {
			LearnMandate(a)
			return
		}
		_, _ = machines.KeepMandate(m)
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

// noAnswer is silent for a machine that greet tried. One that is off presents no host key; one that presented it is on, whatever came
// after. Without a way to ask for the key here, nothing is known of it.
func noAnswer(err error) bool {
	return errors.Is(err, ErrUnreadableKey) && !errors.Is(err, exec.ErrNotFound) && !unsupportedKEX(err)
}

// FollowHub makes this edge use the hub's new machine when cause, a command's failure, says that it changed or that nobody answers.
// It returns the new hub's label, or "" when there is nothing to follow. cfg is brought up to date.
func FollowHub(ctx context.Context, cfg *config.Config, cause error) (string, error) {
	hub, _, err := followHub(ctx, cfg, cause, false)
	return hub, err
}

// followHub is FollowHub; with dry it only says which machine it would use. It also returns the latest hub it heard of, for when that
// one cannot be used.
func followHub(ctx context.Context, cfg *config.Config, cause error, dry bool) (string, machines.Mandate, error) {
	if cfg.Role != config.RoleEdge || cfg.Hub.Host == "" {
		return "", machines.Mandate{}, nil
	}
	known, err := machines.KnownMandate()
	if err != nil {
		return "", known, err
	}
	f := &follower{ctx: ctx, cfg: cfg, known: known, dry: dry}
	if m, ok := movedTo(cause); ok {
		// the hub handed over to this machine, and something was cut before it knew
		if self, err := machines.LocalID(); err == nil && m.Hub.ID == self && m.Term >= known.Term && cfg.Reserve.Host != "" {
			if dry {
				return "this machine", m, nil
			}
			if err := takeOver(ctx, cfg, m.Term); err != nil {
				return "", m, fmt.Errorf("this machine is the hub now, but it could not finish becoming it: %w", err)
			}
			return "this machine", m, nil
		}
		if m.Term < known.Term || m.Term == known.Term && m.Hub.ID != known.Hub.ID {
			return "", known, fmt.Errorf("%s says that the hub is %s now, but that is older than what this machine knows: ignored", cfg.Hub.Host, m.Hub.Label())
		}
		hub, err := f.to(m, maxHops)
		if hub != "" || err == nil {
			return hub, f.known, err
		}
		hub, err = f.askReserves(err) // that machine may be lost too, and another one in its place
		return hub, f.known, err
	}
	if !silent(cause) {
		return "", known, nil
	}
	hub, err := f.askReserves(nil)
	return hub, f.known, err
}

// askReserves looks for a hub later than the known one among the machines the hub introduced. Without one it returns why the machine
// this edge was sent to cannot be used: cause, or what a reserve sent it to.
func (f *follower) askReserves(cause error) (string, error) {
	reserves, err := machines.KnownReserves()
	if err != nil {
		return "", errors.Join(cause, err)
	}
	for _, r := range reserves {
		if r.ID == f.known.Hub.ID && cause != nil {
			continue // it was just tried
		}
		a, err := f.greet(r)
		if m, ok := movedTo(err); ok && m.Term > f.known.Term {
			hub, err := f.to(m, maxHops)
			if hub != "" || err == nil {
				return hub, err
			}
			cause = err
			continue
		}
		if err == nil && a.ID == r.ID && a.Term > f.known.Term {
			return f.adopt(machines.Mandate{Term: a.Term, Hub: r})
		}
	}
	return "", cause
}

type follower struct {
	ctx   context.Context
	cfg   *config.Config
	known machines.Mandate // the latest one heard of: only a later one is followed
	lay   layout.Layout    // the last machine greeted
	dry   bool
}

func (f *follower) asHub(m machines.Machine) config.Hub { return asHub(m, f.cfg.Hub) }

// asHub is m as the hub of an edge that used before: the login key, the alias git uses and the way through a tunnel stay the edge's
// own.
func asHub(m machines.Machine, before config.Hub) config.Hub {
	h := config.Hub{Host: m.Reserve.Host, User: m.Reserve.User, Port: m.Reserve.Port, KeyFile: before.KeyFile, PrevKeyFile: before.PrevKeyFile, Alias: before.Alias,
		OS: "windows", TunnelHost: m.Reserve.TunnelHost, TunnelCommand: before.TunnelCommand, Pairing: before.Pairing} // only a Windows machine can be a reserve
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
	hub := f.asHub(m)
	if _, err := recognize(f.ctx, hub, m.Reserve.HostKey); err != nil {
		return hubview.Announced{}, err
	}
	lay, a, err := greetHub(f.ctx, hub)
	f.lay = lay
	return a, err
}

// recognize checks that hub presents hostKey, on its network or else through its tunnel, and says whether it was through the tunnel.
func recognize(ctx context.Context, hub config.Hub, hostKey string) (tunnel bool, err error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return false, err
	}
	known := filepath.Join(home, ".ssh", "known_hosts")
	_, near := VerifyHostKey(ctx, hostScanner, hub.Host, hub.Port, hostKey, known)
	if near == nil || !hub.Tunneled() {
		return false, near
	}
	// on another network its address may be somebody else's: the key decides, whichever way it is read
	_, err = VerifyHostKey(ctx, tunnelScanner(hub.TunnelHost, hub.TunnelCommand, hub.User), hub.Host, hub.Port, hostKey, known)
	if errors.Is(err, ErrUnreadableKey) && errors.Is(near, ErrUnreadableKey) { // why it could not be read here either (noAnswer)
		err = fmt.Errorf("%w; at its address: %w", err, near)
	}
	return true, err
}

// Reach is the ssh transport to m, a machine that can become the hub, whether or not it is the hub now. Before anything is sent to
// it, it must present the host key the hub introduced it with (D52).
func Reach(ctx context.Context, cfg *config.Config, m machines.Machine) (transport.Sheller, error) {
	before := config.Hub{KeyFile: cfg.Hub.KeyFile}
	if cfg.Role == config.RoleEdge {
		before = cfg.Hub
	}
	key, err := keyPath(before.KeyFile)
	if err != nil {
		return nil, err
	}
	before.KeyFile = key
	hub := asHub(m, before)
	if err := hub.Validate(); err != nil {
		return nil, err
	}
	tunnel, err := recognize(ctx, hub, m.Reserve.HostKey)
	if err != nil {
		return nil, fmt.Errorf("could not reach %s: %w", m.Label(), err)
	}
	if tunnel {
		return hubssh.Tunnel(hub), nil
	}
	hub.TunnelHost, hub.TunnelCommand = "", "" // it answers here
	return hubssh.New(hub), nil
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
		f.known = m
		return "", fmt.Errorf("the hub is %s now, but this machine cannot use it yet: %w", m.Hub.Label(), err)
	}
	m.Term = a.Term
	return f.adopt(m)
}

// adopt leaves m's machine as this edge's hub.
func (f *follower) adopt(m machines.Mandate) (string, error) {
	before, after := f.cfg.Hub, f.asHub(m.Hub)
	was, knew := lastLayout(before)
	if self, err := machines.LocalID(); err != nil || self == m.Hub.ID {
		return "", err // this very machine: becoming the hub is not something an edge follows
	}
	if f.dry {
		return m.Hub.Label(), nil
	}
	alias, to := after.HostAlias(), remoteBase(after.HostAlias(), f.lay.Repos)
	from := to // not known: only the clones that already followed another change
	if knew {
		from = remoteBase(alias, was.Repos)
	}
	todo := following{Host: after.Host, From: union(readFollowing().From, from), To: to}
	if err := todo.save(); err != nil { // before the configuration, which would make this look finished
		return "", err
	}
	err := f.cfg.Update(func(c *config.Config) error {
		if c.Role == config.RoleEdge && c.Hub.SameHub(before) { // otherwise another gitsi process, or the user, changed it meanwhile
			changeHub(c, after, m.Hub.Reserve.HostKey)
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
	if err := todo.finish(f.ctx, f.cfg); err != nil {
		return m.Hub.Label(), fmt.Errorf("git may still go to the previous hub (another command tries again in a minute): %w", err)
	}
	if !knew {
		return m.Hub.Label(), errors.New("the folder of the previous hub is not known here, so a clone made with it still names it; in each one: gitsi share")
	}
	return m.Hub.Label(), nil
}

// following is what is left to do after the configuration names the hub this edge followed, or the machine that took this hub's place,
// or this one as the hub: git has to go there too. It is on disk until it is done, so that a later command ends what a cut, or a file in use, left undone.
type following struct {
	Host string   `json:"host"` // the hub followed; empty when it is this machine
	From []string `json:"from"` // what the remotes of the clones start with
	To   string   `json:"to"`
}

func followingFile() (string, error) {
	cfg, err := config.Path()
	return filepath.Join(filepath.Dir(cfg), "follow.json"), err
}

// readFollowing is the zero value when nothing is left, or when it cannot be read: it is written again whole.
func readFollowing() (p following) {
	if file, err := followingFile(); err == nil {
		if b, err := fsx.ReadFileRetry(file); err == nil && json.Unmarshal(b, &p) != nil {
			return following{}
		}
	}
	return p
}

func (p following) save() error {
	file, err := followingFile()
	if err != nil {
		return err
	}
	b, err := json.Marshal(p)
	if err != nil {
		return err
	}
	return fsx.WriteFileAtomic(file, b, 0o600)
}

func (p following) finish(ctx context.Context, cfg *config.Config) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	dir := filepath.Join(home, ".ssh")
	if cfg.Role == config.RoleHub {
		if b, rerr := os.ReadFile(filepath.Join(dir, "config")); rerr == nil && strings.Contains(string(b), blockStart) {
			err = removeSSHBlock(filepath.Join(dir, "config"))
		}
	} else {
		err = errors.Join(os.MkdirAll(dir, 0o700), writeSSHConfig(dir, cfg))
	}
	for _, from := range p.From { // also without the SSH configuration: they do not depend on each other
		err = errors.Join(err, redirectRemotes(ctx, gitx.New(""), cfg.Hub.HostAlias(), layout.ForHub(cfg, home).Repos, from, p.To))
	}
	if err != nil {
		return err
	}
	file, err := followingFile()
	if err != nil {
		return err
	}
	return os.Remove(file)
}

// FinishFollowing ends, at the start of a command, what following the hub left undone. It says nothing, and is not tried again for a
// minute.
func FinishFollowing(ctx context.Context, cfg *config.Config) {
	file, err := followingFile()
	if err != nil {
		return
	}
	if info, err := os.Stat(file); err != nil || time.Since(info.ModTime()).Abs() < time.Minute {
		return
	}
	p := readFollowing()
	if here := p.Host == ""; here != (cfg.Role == config.RoleHub) || !here && !usesAddress(cfg.Hub, p.Host) { // it did not get to follow it, or was paired with another one since
		_ = os.Remove(file)
		return
	}
	if p.finish(ctx, cfg) != nil {
		_ = p.save()
	}
}

// lastLayout is what hub announced when it was last asked, on whichever of its addresses that was.
func lastLayout(hub config.Hub) (layout.Layout, bool) {
	for _, a := range union([]string{hub.Host}, hub.Addresses...) {
		hub.Host = a
		if lay, ok := (&hubview.Resolver{Config: &config.Config{Hub: hub}}).Cached(); ok {
			return lay, true
		}
	}
	return layout.Layout{}, false
}

// remoteBase is what the remotes of the repos in repos start with, on an edge whose git reaches the hub as alias.
func remoteBase(alias, repos string) string { return alias + ":" + localBase(repos) }

// localBase is the same on the hub itself, where the bridge is one more folder.
func localBase(repos string) string { return strings.TrimRight(filepath.ToSlash(repos), "/") + "/" }

// redirectRemotes makes every clone of this user whose remote starts with from use the hub at to. The clones are not known, so it
// is a rule of git's own (url.<base>.insteadOf) in the user's configuration, one for each folder the hub had before. own is the
// bridge folder of this machine, which its clones name when it is, or was, the hub.
func redirectRemotes(ctx context.Context, g *gitx.Git, alias, own, from, to string) error {
	key, rules := "url."+to+".insteadof", cloneRules(ctx, g, alias, own)
	olds, done := []string{from}, map[string]bool{}
	for _, r := range rules { // those of earlier changes must lead to the hub of now, not to a hub that was
		olds = union(olds, r.old)
		done[r.old] = done[r.old] || r.key == key
	}
	if from == localBase(own) {
		olds = union(olds, filepath.FromSlash(from)) // how a clone made on the hub names it
	}
	for _, old := range olds {
		if filepath.ToSlash(old) == to || done[old] {
			continue
		}
		if _, err := g.Out(ctx, "config", "--global", "--add", "url."+to+".insteadOf", old); err != nil {
			return err
		}
	}
	// only now: a cut before leaves both, and the next change finds what the earlier ones redirected
	return dropRules(ctx, g, slices.DeleteFunc(rules, func(r cloneRule) bool { return r.key == key }))
}

// pointClones makes the clones that followed the hub to other machines go to repos, the folder of the hub this edge was just paired
// with by hand.
func pointClones(ctx context.Context, env *module.Env, repos string) {
	home, err := os.UserHomeDir()
	if err == nil {
		alias := env.Config.Hub.HostAlias()
		to := remoteBase(alias, repos)
		err = redirectRemotes(ctx, gitx.New(""), alias, layout.ForHub(env.Config, home).Repos, to, to)
	}
	if err != nil {
		fmt.Fprintf(env.Stderr, "Warning: the clones of this machine may still go to the folder of an earlier hub: %v\n", err)
	}
}

// dropCloneRules removes from the user's git configuration every rule gitsi left there.
func dropCloneRules(ctx context.Context, cfg *config.Config, home string) error {
	g := gitx.New("")
	return dropRules(ctx, g, cloneRules(ctx, g, cfg.Hub.HostAlias(), layout.ForHub(cfg, home).Repos))
}

// cloneRule is one of the rules redirectRemotes left: its key in git's configuration, and what it redirects.
type cloneRule struct{ key, old string }

func cloneRules(ctx context.Context, g *gitx.Git, alias, own string) (rules []cloneRule) {
	out, _ := g.Out(ctx, "config", "--global", "--get-regexp", `^url\..*\.insteadof$`) // it fails when there is none
	for line := range strings.Lines(out) {
		key, old, ok := strings.Cut(strings.TrimSpace(line), ".insteadof ")
		if !ok || !strings.HasPrefix(old, alias+":") && localBase(old) != localBase(own) {
			continue // the user's own
		}
		rules = append(rules, cloneRule{key + ".insteadof", old})
	}
	return rules
}

func dropRules(ctx context.Context, g *gitx.Git, rules []cloneRule) error {
	for _, r := range rules {
		if _, err := g.Out(ctx, "config", "--global", "--unset-all", r.key); err != nil && !strings.Contains(err.Error(), "exit status 5") {
			return err // 5: already gone, this base had several rules
		}
	}
	return nil
}
