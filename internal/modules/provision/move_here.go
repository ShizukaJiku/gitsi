package provision

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/bridge"
	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/devstack"
	"github.com/ShizukaJiku/gitsi/internal/fsx"
	"github.com/ShizukaJiku/gitsi/internal/gateway"
	"github.com/ShizukaJiku/gitsi/internal/gitx"
	"github.com/ShizukaJiku/gitsi/internal/hubop"
	"github.com/ShizukaJiku/gitsi/internal/layout"
	"github.com/ShizukaJiku/gitsi/internal/machines"
	"github.com/ShizukaJiku/gitsi/internal/module"
	"github.com/ShizukaJiku/gitsi/internal/policy"
	"github.com/ShizukaJiku/gitsi/internal/progress"
	"github.com/ShizukaJiku/gitsi/internal/prompt"
	"github.com/ShizukaJiku/gitsi/internal/safe"
	"github.com/ShizukaJiku/gitsi/internal/watch"
)

// `gitsi move here` makes this machine the hub and the hub an edge (docs/DECISIONS.md, D54). The hub does the work
// (move_here_hub.go): it copies what this machine lacks, closes its SSH server, copies the last, hands over and opens it again.
// This file is the machine that becomes the hub.

// places are the folders of a hub that an edge does not keep under the same name: a hub's own, or their copy on a reserve.
type places struct{ repos, devstack, gateway string }

// reserveSuffix names, next to each of those folders, the copy a machine keeps while it is not the hub. Out of the hub's name, a
// push from an edge that still uses the machine that was the hub fails, instead of landing where nobody looks.
const (
	reserveSuffix = ".reserve"
	edgeSuffix    = ".edge" // what an edge had under that name, while it is the hub
	registerFile  = machines.Folder + "/machines.json"
)

func placesOf(cfg *config.Config, lay layout.Layout) (places, error) {
	opts, err := gateway.LocalOptions()
	if err != nil {
		return places{}, err
	}
	p := places{filepath.FromSlash(lay.Repos), devstack.Root(lay.Home), filepath.Clean(opts.Directory)}
	if cfg.Role != config.RoleHub {
		p = places{p.repos + reserveSuffix, p.devstack + reserveSuffix, p.gateway + reserveSuffix}
	}
	return p, nil
}

func ownPlaces(cfg *config.Config) (layout.Layout, places, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return layout.Layout{}, places{}, err
	}
	lay := layout.ForHub(cfg, home)
	p, err := placesOf(&config.Config{Role: config.RoleHub}, lay)
	return lay, p, err
}

// publishOwn leaves this gitsi in this machine's gitsi folder, where the hub runs it to look at this machine and to copy here.
func publishOwn(cfg *config.Config) error {
	lay, _, err := ownPlaces(cfg)
	if err != nil {
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	_, err = publishHubSelf(exe, filepath.FromSlash(lay.Binary))
	return err
}

// asideOf names, next to dir, where what is set aside of it goes; nothing is deleted.
func asideOf(dir string) string { return dir + asideSuffix() }

func asideSuffix() string { return ".before-" + time.Now().Format("20060102-150405.000") }

// setAside renames dir out of the way.
func setAside(dir string) error { return moveIfThere(dir, asideOf(dir)) }

func moveIfThere(from, to string) error {
	if !exists(from) {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(to), 0o700); err != nil {
		return err
	}
	return fsx.RenameRetry(from, to)
}

// becomeHub puts the copy in its place. Cut at any point, running it again goes on.
func (p places) becomeHub() error {
	for _, dir := range []string{p.repos, p.devstack, p.gateway} {
		if !exists(dir + reserveSuffix) {
			continue // done
		}
		var err error
		if dir == p.repos || exists(dir+edgeSuffix) {
			err = setAside(dir)
		} else {
			err = moveIfThere(dir, dir+edgeSuffix)
		}
		if err == nil {
			err = fsx.RenameRetry(dir+reserveSuffix, dir)
		}
		if err != nil {
			return fmt.Errorf("%w (close what uses it: a terminal or an editor in that folder)", err)
		}
	}
	return nil
}

const (
	moveReadyOp    = "setup.move-ready"
	moveActivateOp = "setup.move-activate"
)

// readyArgs prepare the copy of a reserve.
type readyArgs struct {
	Create   map[string]string `json:"create,omitempty"`   // repo -> branch of its HEAD
	Drop     []string          `json:"drop,omitempty"`     // repos the hub no longer has
	Projects []string          `json:"projects,omitempty"` // projects the hub no longer has
	Files    []string          `json:"files,omitempty"`    // private files and certificates the hub no longer has
	// Repo -> ref -> commit it holds: refs the hub deleted, and those it is about to replace, which are only noted.
	Unref   map[string]map[string]string `json:"unref,omitempty"`
	Replace map[string]map[string]string `json:"replace,omitempty"`
	Done    *machines.Machine            `json:"done,omitempty"` // the copy is complete, and this is the hub that made it
	Term    int                          `json:"term,omitempty"` // of the hub that copies
	// Project -> what the hub has deployed of it, with Done.
	Deployed map[string]*devstack.Plan `json:"deployed,omitempty"`
}

// staleHub refuses the hub with that term when a later one is known here: it was replaced, and would undo the copy of the other.
func staleHub(cfg *config.Config, term int) error {
	latest, err := latestTerm(cfg)
	if err == nil && term < latest {
		err = &hubop.Error{Code: hubop.CodeForbidden, Message: fmt.Sprintf("this machine knows a later change of hub (number %d; yours is %d), so it takes no copy of an earlier one", latest, term)}
	}
	return err
}

// latestTerm is the latest change of hub this machine knows: what it follows, or that of a hub that already copied here, which it
// may not follow yet.
func latestTerm(cfg *config.Config) (int, error) {
	known, err := machines.KnownMandate()
	if err != nil {
		return 0, err
	}
	self, err := machines.LocalID()
	if err != nil || cfg.Role == config.RoleHub {
		return known.Term, err
	}
	copies, err := machines.Of(cfg).Copies()
	return max(known.Term, copies[self].Term), err
}

func hubMoveReady(ctx context.Context, env *module.Env, raw json.RawMessage, _ func(hubop.Event)) (any, error) {
	var a readyArgs
	if err := hubop.Args(raw, &a); err != nil {
		return nil, err
	}
	if env.Config.Role == config.RoleHub {
		return nil, &hubop.Error{Code: hubop.CodeForbidden, Message: "this machine is the hub: it takes no copy of another one"}
	}
	if err := finishLeaving(ctx, env); err != nil { // a push would still land in the folders of the hub it was
		return nil, err
	}
	var bad []error
	for name, branch := range a.Create {
		bad = append(bad, safe.Name("repo name", name), safe.Branch(branch))
	}
	for _, name := range a.Drop {
		bad = append(bad, safe.Name("repo name", name))
	}
	for _, name := range a.Projects {
		bad = append(bad, safe.FileName(name), safe.Name("project", name))
	}
	for name := range a.Deployed {
		bad = append(bad, safe.FileName(name), safe.Name("project", name))
	}
	for _, name := range a.Files {
		if !strings.HasPrefix(name, projectPrefix) && !strings.HasPrefix(name, caPrefix) {
			bad = append(bad, fmt.Errorf("%q is not a file of the copy", name))
		}
	}
	for _, all := range []map[string]map[string]string{a.Unref, a.Replace} {
		for name, refs := range all {
			bad = append(bad, safe.Name("repo name", name))
			for ref, commit := range refs {
				if !strings.HasPrefix(ref, "refs/") || !commitRe.MatchString(commit) {
					bad = append(bad, fmt.Errorf("invalid ref %q", ref))
				}
			}
		}
	}
	if err := errors.Join(bad...); err != nil {
		return nil, &hubop.Error{Code: hubop.CodeInvalid, Message: err.Error()}
	}
	self, err := machines.LocalID()
	if err != nil {
		return nil, err
	}
	if err := staleHub(env.Config, a.Term); err != nil {
		return nil, err
	}
	// noted before anything changes: from now on a hub this one replaced must not copy here, not even over an incomplete copy
	if err := machines.Of(env.Config).KeepCopy(self, func(c *machines.Copy) { c.Term = max(c.Term, a.Term) }); err != nil {
		return nil, err
	}
	lay, err := env.HubLayout(ctx)
	if err != nil {
		return nil, err
	}
	at, err := placesOf(env.Config, lay)
	if err != nil {
		return nil, err
	}
	for _, dir := range []string{at.repos, at.devstack, at.gateway} { // becomeHub only replaces what has a copy
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, err
		}
	}
	for _, name := range a.Drop {
		if err := setAside(filepath.Join(at.repos, name+".git")); err != nil {
			return nil, err
		}
	}
	for _, name := range a.Projects {
		if !exists(filepath.Join(at.devstack, name)) {
			continue
		}
		if err := moveIfThere(filepath.Join(at.devstack, name), filepath.Join(asideOf(at.devstack), name)); err != nil { // in the folder it would still be a project
			return nil, err
		}
	}
	day := ".before-" + time.Now().Format("20060102") // one folder a day: a copy is made every 15 minutes
	for _, name := range a.Files {
		file, err := movedPath(lay, at, name)
		if err != nil {
			return nil, err
		}
		root := at.devstack
		if strings.HasPrefix(name, caPrefix) {
			root = at.gateway
		}
		rel, err := filepath.Rel(root, file)
		if err != nil {
			return nil, err
		}
		if err := moveIfThere(file, filepath.Join(root+day, rel)); err != nil {
			return nil, err
		}
	}
	for name, refs := range a.Unref {
		for ref, commit := range refs {
			// git keeps the commit for two weeks at least, and the audit says which one it was
			if _, err := gitx.New("").Out(ctx, "-c", "safe.directory=*", "--git-dir", filepath.Join(at.repos, name+".git"), "update-ref", "--no-deref", "-d", ref, commit); err != nil {
				return nil, err
			}
			_ = policy.Audit(env.Config.Policy, "reserve.unref", name+" "+ref+" "+commit)
		}
	}
	for name, refs := range a.Replace {
		for ref, commit := range refs {
			_ = policy.Audit(env.Config.Policy, "reserve.replace", name+" "+ref+" "+commit)
		}
	}
	for name, branch := range a.Create {
		if bare := filepath.Join(at.repos, name+".git"); !exists(filepath.Join(bare, "HEAD")) {
			if err := bridge.Create(ctx, bare, branch); err != nil {
				return nil, err
			}
		}
	}
	if a.Done != nil {
		if err := a.Done.Valid(); err != nil {
			return nil, &hubop.Error{Code: hubop.CodeInvalid, Message: err.Error()}
		}
		for name, plan := range a.Deployed {
			if work := filepath.Join(at.devstack, name); exists(work) {
				if err := devstack.BringPlan(work, plan); err != nil {
					return nil, err
				}
			}
		}
		return struct{}{}, machines.Of(env.Config).KeepCopy(self, func(c *machines.Copy) {
			*c = machines.Copy{At: time.Now(), From: *a.Done, Term: c.Term, Kept: c.Kept}
		})
	}
	return struct{}{}, nil
}

var commitRe = regexp.MustCompile(`^[0-9a-f]{40,64}$`)

type activateArgs struct {
	Term int `json:"term"`
}

func hubMoveActivate(ctx context.Context, env *module.Env, raw json.RawMessage, _ func(hubop.Event)) (any, error) {
	var a activateArgs
	if err := hubop.Args(raw, &a); err != nil {
		return nil, err
	}
	return struct{}{}, takeOver(ctx, env.Config, a.Term)
}

// takeOver makes this machine the hub with that term, which the machine that was the hub handed over. It may be run again: by that
// machine, or by any command here that finds out, when the first time was cut.
func takeOver(ctx context.Context, cfg *config.Config, term int) error {
	path, err := config.Path()
	if err != nil {
		return err
	}
	release, err := fsx.Lock(filepath.Join(filepath.Dir(path), "take-over.lock"), 30*time.Second)
	if err != nil {
		return err
	}
	defer release()
	fresh, err := config.Load() // another process may have done it
	if err != nil {
		return err
	}
	self, err := machines.LocalID()
	if err != nil {
		return err
	}
	known, err := machines.KnownMandate()
	if err != nil {
		return err
	}
	mine := known.Term == term && known.Hub.ID == self
	switch {
	case fresh.Role == config.RoleHub && mine:
		*cfg = *fresh
		return nil
	case fresh.Role == config.RoleHub:
		return &hubop.Error{Code: hubop.CodeForbidden, Message: "this machine is already the hub"}
	case !mine && term <= known.Term:
		return &hubop.Error{Code: hubop.CodeForbidden, Message: fmt.Sprintf("change of hub number %d is not later than the one this machine knows (%d)", term, known.Term)}
	}
	lay, at, err := ownPlaces(fresh)
	if err != nil {
		return err
	}
	was, knew := lastLayout(fresh.Hub)
	if err := at.becomeHub(); err != nil {
		return err
	}
	if _, err := machines.KeepMandate(machines.Mandate{Term: term, Hub: machines.Machine{ID: self}}); err != nil {
		return err
	}
	before := fresh.Hub
	err = cfg.Update(func(c *config.Config) error {
		leaveHub(c)
		c.Role, c.Hub = config.RoleHub, config.Hub{KeyFile: before.KeyFile, PrevKeyFile: before.PrevKeyFile, Alias: before.Alias} // the reserves admit this key, not another, and its clones name the alias
		return nil
	})
	if err != nil {
		return err
	}
	_ = policy.Audit(cfg.Policy, "hub.take-over", fmt.Sprintf("term %d, from %s@%s", term, before.User, before.Host))
	// from here on this machine is the hub; what is left only makes its own clones go to the folder
	alias := before.HostAlias()
	to := localBase(lay.Repos)
	from := to // not known: only the clones that already followed another change
	if knew {
		from = remoteBase(alias, was.Repos)
	} else {
		err = errors.New("the folder of the previous hub is not known, so the clones still name it")
	}
	todo := following{From: union(readFollowing().From, from), To: to}
	err = errors.Join(err, todo.save(), todo.finish(ctx, cfg)) // a later command tries again what fails
	if err != nil {
		_ = policy.Audit(cfg.Policy, "hub.take-over", "remotes: "+err.Error())
	}
	return nil
}

// movePoll is how often this machine asks how the move goes, and moveWait how long it waits without an answer. Variables for tests.
var (
	movePoll = 2 * time.Second
	moveWait = 20 * time.Minute // the hub opens SSH again before that, whatever happens (closeForMove)
)

func moveHereCmd(ctx context.Context, env *module.Env, args []string) error {
	fs := module.NewFlagSet("move here", env.Stderr)
	dry := fs.Bool("dry-run", false, "check everything and say what would be done, without doing it")
	force := fs.Bool("force", false, "the hub is lost: take its place with the last copy of what it held")
	yes := fs.Bool("yes", false, "do not ask")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, out := env.Config, env.Stdout
	switch {
	case fs.NArg() != 0:
		return errors.New("usage: gitsi move here [-dry-run] [-force] [-yes]")
	case cfg.Role == config.RoleHub:
		return errors.New("this machine is already the hub")
	case cfg.Reserve.Host == "":
		return errors.New("this machine is not prepared to be the hub. Once, as Administrator: gitsi setup hub -reserve")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	if *force {
		return forceHere(ctx, env, home, *dry, *yes)
	}
	lay, _, err := ownPlaces(cfg)
	if err != nil {
		return err
	}
	if err := publishOwn(cfg); err != nil {
		return fmt.Errorf("nothing was changed: %w", err)
	}
	req, err := moveRequest(ctx, env, home)
	if err != nil {
		return fmt.Errorf("nothing was changed: %w", err)
	}
	end := env.Progress().Phase("Checking both machines")
	var plan movePlan
	req.Check = true
	err = env.CallHub(ctx, moveStartOp, req, &plan, nil)
	end()
	if err != nil {
		return fmt.Errorf("nothing was changed: %w", err)
	}
	fmt.Fprintf(out, "This machine becomes the hub, and %s one of its edges.\n", cfg.Hub.Host)
	fmt.Fprintf(out, "  To copy: %d repos, %d projects, %d files. The hub works meanwhile; then it closes for the last copy, and the edges wait.\n", plan.Repos, plan.Projects, plan.Files)
	for _, s := range plan.Stacks {
		fmt.Fprintln(out, watch.Printable(fmt.Sprintf("  The devstack %s (%s) stops there and starts here, with empty volumes.", s.Project, s.Environment), 300))
	}
	if plan.Images > 0 {
		fmt.Fprintf(out, "  %d Docker images to copy.\n", plan.Images)
	}
	if len(plan.Stacks) > 0 && plan.Memory < plan.HubMemory {
		fmt.Fprintf(out, "  Warning: Docker has less memory here (%s) than on the hub (%s)\n", progress.Bytes(plan.Memory), progress.Bytes(plan.HubMemory))
	}
	for _, m := range plan.Missing {
		fmt.Fprintln(out, watch.Printable("  This machine lacks, to build the projects: "+m, 300))
	}
	if cfg.Hub.TunnelHost != "" && cfg.Reserve.TunnelHost == "" {
		fmt.Fprintln(out, "  Warning: this machine has no tunnel, so the edges on other networks will not reach the hub (docs/TUNNEL.md)")
	}
	if *dry {
		fmt.Fprintln(out, "\nNothing was changed (-dry-run).")
		return nil
	}
	if !*yes && !prompt.Confirm(env.Stdin, out, "Continue?") {
		return errors.New("cancelled: nothing was changed")
	}

	// nobody uses an edge's mailbox: what it holds is of an earlier time as the hub, and must not be delivered again
	mail := filepath.FromSlash(lay.Mailbox)
	aside := asideOf(mail)
	if n, err := waitingMail(mail); n > 0 || err != nil { // it may be only here, so it does not expire (internal/cleanup)
		if err := (&hubMove{env: env}).kept(aside); err != nil {
			return fmt.Errorf("nothing was changed: %w", err)
		}
	}
	if err := moveIfThere(mail, aside); err != nil {
		return fmt.Errorf("nothing was changed: %w", err)
	}
	req.Check = false
	if err := env.CallHub(ctx, moveStartOp, req, nil, nil); err != nil && !silent(err) { // without an answer it may have started: waitMove asks
		return fmt.Errorf("nothing was changed: %w", err)
	}
	if err := waitMove(ctx, env); err != nil {
		for _, s := range plan.Stacks {
			fmt.Fprintf(out, "  If this machine ends up as the hub, start its devstack: %s\n", watch.Printable("gitsi "+strings.Join(upCommand(s), " "), 2000))
		}
		return err
	}
	fmt.Fprintln(out, "\nDone. This machine is the hub, and the other edges follow it by themselves.")
	fmt.Fprintln(out, "  To publish gitsi for edges of other systems: gitsi update")
	fmt.Fprintln(out, "  What the machine that was the hub may do as an edge is off until it says so, there: gitsi policy")
	if plan.ClipAuto && !env.Config.Clip.Auto {
		fmt.Fprintln(out, "  The other machine sent every copy of its clipboard; this one, only with the hotkey. To send every copy: \"Send every copy\" in the tray menu")
	}
	startStacks(ctx, env, plan.Stacks)
	return nil
}

// moveRequest is what the hub needs to know of this machine, after checking that it lets in everyone the hub does.
func moveRequest(ctx context.Context, env *module.Env, home string) (moveStart, error) {
	cfg := env.Config
	var a reserveAdmitted
	if err := env.CallHub(ctx, reserveAdmittedOp, nil, &a, nil); err != nil {
		return moveStart{}, err
	}
	list, err := toAdmit(a, cfg.Hub, hubIPs(ctx, cfg.Hub))
	if err != nil {
		return moveStart{}, err
	}
	hubNow := hubIPs(ctx, config.Hub{Host: cfg.Hub.Host}) // it had other addresses, which nobody needs to admit now
	var admitted []string
	for _, e := range list {
		fp, err := Fingerprint(e.PublicKey)
		if err != nil {
			return moveStart{}, err
		}
		admitted = append(admitted, fp)
		i := slices.IndexFunc(cfg.Edges, func(o config.Edge) bool { return o.Key == fp })
		if i < 0 {
			return moveStart{}, fmt.Errorf("%s would not get in here: run again, as Administrator, gitsi setup hub -reserve", watch.Printable(e.Name, 100))
		}
		from := e.Addresses
		if e.PublicKey == a.Hub.PublicKey {
			from = hubNow
		}
		for _, address := range from { // the firewall here admits only the ones on record
			if !slices.Contains(cfg.Edges[i].Addresses, address) {
				return moveStart{}, fmt.Errorf("%s would not get in here from %s: run again, as Administrator, gitsi setup hub -reserve", watch.Printable(e.Name, 100), address)
			}
		}
	}
	for _, e := range cfg.Edges {
		if !slices.Contains(admitted, e.Key) {
			return moveStart{}, fmt.Errorf("the hub no longer admits %s, and this machine would let it in again: run again, as Administrator, gitsi setup hub -reserve", watch.Printable(e.Name, 100))
		}
	}
	id, err := machines.LocalID()
	if err != nil {
		return moveStart{}, err
	}
	h, you := cfg.Hub, hubAsReserve(cfg.Hub, home)
	if you.HostKey == "" {
		return moveStart{}, fmt.Errorf("the host key of %s is not in ~/.ssh/known_hosts, so the edges could not recognize it later: gitsi setup edge -host %s -user %s", h.Host, h.Host, h.User)
	}
	known, err := machines.KnownMandate()
	return moveStart{ID: id, You: you, Term: known.Term}, err
}

// hubAsReserve is how this edge reaches its hub, for when that one is an edge.
func hubAsReserve(h config.Hub, home string) machines.Reserve {
	return machines.Reserve{Reserve: config.Reserve{Host: h.Host, Port: cmp.Or(h.Port, 22), TunnelHost: h.TunnelHost}, User: h.User,
		HostKey: knownFingerprint(filepath.Join(home, ".ssh", "known_hosts"), h.Host, h.Port)}
}

// waitMove follows the move until this machine is the hub or the hub says that it stays. While the hub's SSH server is closed
// nobody answers.
func waitMove(ctx context.Context, env *module.Env) error {
	quiet := *env
	quiet.Stdout = io.Discard
	last, heard := "", time.Now()
	tick := time.NewTicker(movePoll)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return fmt.Errorf("the hub goes on with the move by itself (gitsi machines says which one is the hub): %w", ctx.Err())
		case <-tick.C:
		}
		if now, err := config.Load(); err == nil && now.Role == config.RoleHub {
			*env.Config = *now
			return nil
		}
		var p moveProgress
		err := quiet.CallHub(ctx, moveProgressOp, nil, &p, nil)
		if _, moved := movedTo(err); moved {
			if _, err := FollowHub(ctx, env.Config, err); err != nil {
				return err
			}
			if env.Config.Role != config.RoleHub {
				return fmt.Errorf("the hub is another machine now: %s@%s", env.Config.Hub.User, env.Config.Hub.Host)
			}
			return nil
		}
		switch {
		case err == nil && p.State == moveFailed:
			return fmt.Errorf("the hub is still the hub, as it was: %s", watch.Printable(p.Error, 2000))
		case err == nil && p.State != moveRunning:
			return errors.New("the hub did not start the move, so nothing was changed: run the command again")
		case err == nil:
			heard = time.Now()
			if p.Step != "" && p.Step != last {
				last = p.Step
				fmt.Fprintln(env.Stdout, watch.Printable("  "+p.Step, 200))
			}
		case time.Since(heard) > moveWait:
			return fmt.Errorf("the hub has not answered for %s, so it is not known whether it handed over. Check that it is on; any gitsi command here finishes the change when it did: %w", moveWait, err)
		}
	}
}
