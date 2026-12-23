package provision

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/devstack"
	"github.com/ShizukaJiku/gitsi/internal/fault"
	"github.com/ShizukaJiku/gitsi/internal/fsx"
	"github.com/ShizukaJiku/gitsi/internal/layout"
	"github.com/ShizukaJiku/gitsi/internal/machines"
	"github.com/ShizukaJiku/gitsi/internal/module"
	"github.com/ShizukaJiku/gitsi/internal/policy"
	"github.com/ShizukaJiku/gitsi/internal/procx"
	"github.com/ShizukaJiku/gitsi/internal/prompt"
	"github.com/ShizukaJiku/gitsi/internal/winps"
)

// `setup move -finish` makes this hub an edge of the one it was copied to, and `-undo` brings it back. Nothing is deleted: the
// hub's state waits in a folder of its own, because an edge uses some of the same names. config.Move is written before the first
// change, so a run that was cut can always be undone.

// hubFolders are the folders, in gitsi's home, that make a machine a hub. The bridge repos stay where they are: an edge has none.
var hubFolders = []string{"devstack", "gateway", "mailbox", "jobs", "work", "watch", "clip", "mirror", "docker-ssh", machines.Folder}

// handover is one -finish or -undo.
type handover struct {
	env    *module.Env
	hub    *newHub // nil in -undo when it does not answer
	sys    System  // nil where gitsi does not manage the SSH server
	lay    layout.Layout
	own    string // ~/.gitsi: the gateway lives there even when the hub's home is another folder
	docker func(context.Context) (string, error)
}

func newHandover(env *module.Env, hub *newHub, sys System) (*handover, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	return &handover{env: env, hub: hub, sys: sys, lay: layout.ForHub(env.Config, home), own: filepath.Join(home, ".gitsi"), docker: composeContainers}, nil
}

// composeContainers prints the running containers Compose started and the folder of each one's file.
func composeContainers(ctx context.Context) (string, error) {
	out, err := procx.Background(exec.CommandContext(ctx, "docker", "ps", "--format", `{{.Names}}`+"\t"+`{{.Label "com.docker.compose.project.working_dir"}}`)).Output()
	return string(out), err
}

// busy says what still runs on this hub and would lose its files.
func (m *handover) busy(ctx context.Context) error {
	var problems []string
	root := devstack.Root(m.lay.Home)
	projects, _ := os.ReadDir(root)
	for _, p := range projects {
		if !p.IsDir() {
			continue
		}
		release, err := devstack.LockProject(filepath.Join(root, p.Name()))
		if err != nil {
			problems = append(problems, err.Error())
			continue
		}
		release()
	}
	running, _ := filepath.Glob(filepath.Join(filepath.FromSlash(m.lay.Jobs), "*", "running"))
	for _, file := range running { // a job holds this lock while it runs
		release, err := fsx.Lock(file, 0)
		if errors.Is(err, fsx.ErrLocked) {
			problems = append(problems, "job "+filepath.Base(filepath.Dir(file))+" is still running")
		} else if err == nil {
			release()
		}
	}
	if list, err := m.docker(ctx); err == nil { // without Docker, or with its engine stopped, nothing runs
		var names []string
		for line := range strings.Lines(list) {
			name, dir, _ := strings.Cut(strings.TrimSpace(line), "\t")
			if rel, err := filepath.Rel(root, dir); dir != "" && err == nil && filepath.IsLocal(rel) {
				names = append(names, name)
			}
		}
		if len(names) > 0 {
			slices.Sort(names)
			problems = append(problems, fmt.Sprintf("%d devstack containers are running. Stop them with 'gitsi devstack stop'; the ones it leaves: docker stop %s", len(names), strings.Join(names, " ")))
		}
	}
	if len(problems) > 0 {
		return fmt.Errorf("this hub is in use, so nothing was changed:\n  %s", strings.Join(problems, "\n  "))
	}
	return nil
}

// sshRule reads what gitsi's firewall rule admits and its port; no addresses when gitsi does not manage it here.
func (m *handover) sshRule(ctx context.Context) (admitted []string, port int, err error) {
	if m.sys == nil {
		return nil, 0, nil
	}
	if admitted, err = admittedAddresses(ctx, m.sys); err != nil || len(admitted) == 0 {
		return nil, 0, err
	}
	out, err := m.sys.PowerShell(ctx, winps.SSHRulePort)
	if err != nil {
		return nil, 0, err
	}
	if _, err := fmt.Sscan(out, &port); err != nil || port < 1 || port > 65535 {
		return nil, 0, fmt.Errorf("the port of the gitsi-ssh rule is not a number: %q", strings.TrimSpace(out))
	}
	return admitted, port, nil
}

// closeSSH lets no edge in any more and ends the sessions they have open.
const closeSSH = `$ErrorActionPreference = 'Stop'
Get-NetFirewallRule -Name 'gitsi-ssh*' | Remove-NetFirewallRule
Stop-Service sshd
Set-Service -Name sshd -StartupType Manual
Get-CimInstance Win32_Process -Filter "Name='gitsi.exe'" | Where-Object { $_.CommandLine -like '*serve --stdio*' } |
  ForEach-Object { Stop-Process -Id $_.ProcessId -Force -ErrorAction SilentlyContinue }`

func openSSH(port int, admitted []string) string {
	return "$ErrorActionPreference = 'Stop'\n" + admitScript(port, admitted) + "\nSet-Service -Name sshd -StartupType Automatic\nStart-Service sshd"
}

func (m *handover) finish(ctx context.Context, dry, yes bool) error {
	out, to := m.env.Stdout, m.env.Config.Move.Hub
	if err := m.busy(ctx); err != nil && !dry {
		return err
	} else if err != nil {
		fmt.Fprintf(out, "Before finishing: %v\n", err)
	}
	admitted, port, err := m.sshRule(ctx)
	if err != nil && !dry {
		return fmt.Errorf("nothing was changed: %w", err)
	}
	if err := moveTo(ctx, m.env, m.hub, dry, yes, false); err != nil {
		return err
	}
	aside := "hub-" + time.Now().Format("20060102-150405")
	fmt.Fprintf(out, "\nThis machine stops being a hub and uses %s@%s as its own:\n", to.User, to.Host)
	if len(admitted) > 0 {
		fmt.Fprintf(out, "  - its SSH server stops and the firewall no longer admits %s\n", strings.Join(admitted, ", "))
	} else {
		fmt.Fprintln(out, "  - its SSH server is left as it is: gitsi has no firewall rule here")
	}
	fmt.Fprintf(out, "  - the waiting mailbox items go to the new hub\n  - its state goes to %s; the bridge repos stay in %s. Nothing is deleted\n", filepath.Join(filepath.FromSlash(m.lay.Home), aside), filepath.FromSlash(m.lay.Repos))
	if dry {
		fmt.Fprintln(out, "\nNothing was changed (-dry-run).")
		return nil
	}
	if !yes && !prompt.Confirm(m.env.Stdin, m.env.Stdout, "'gitsi setup move -undo' brings it back. Continue?") {
		return errors.New("cancelled: this machine is still the hub")
	}

	err = m.env.Config.Update(func(c *config.Config) error {
		c.Move.Aside, c.Move.PrevHub, c.Move.Admitted, c.Move.SSHPort = aside, c.Hub, admitted, port
		return nil
	})
	if err != nil {
		return err
	}
	if err := m.handOver(ctx, aside); err != nil {
		if back := m.restore(context.WithoutCancel(ctx)); back != nil {
			return fmt.Errorf("%w\nIt could not be put back as it was: %w\nRun: gitsi setup move -undo", err, back)
		}
		return fmt.Errorf("%w\nEverything is back as it was: this machine is still the hub", err)
	}
	return nil
}

// handOver does the change. SSH closes first, so that nothing arrives here after the last copy.
func (m *handover) handOver(ctx context.Context, aside string) error {
	if len(m.env.Config.Move.Admitted) > 0 {
		if _, err := m.sys.PowerShell(ctx, closeSSH); err != nil {
			return fmt.Errorf("could not close SSH: %w", err)
		}
	}
	if err := moveTo(ctx, m.env, m.hub, false, true, true); err != nil {
		return err
	}
	for _, root := range []string{filepath.FromSlash(m.lay.Home), m.own} { // often the same one: the second time nothing is left
		for _, name := range hubFolders {
			if err := moveIfThere(filepath.Join(root, name), filepath.Join(root, aside, name)); err != nil {
				return fmt.Errorf("%w (close what uses it: the tray, a terminal or an editor in that folder)", err)
			}
		}
	}
	to := m.env.Config.Move.Hub
	if err := m.sshBlock(to); err != nil {
		return err
	}
	return m.env.Config.Update(func(c *config.Config) error {
		c.Role, c.Hub = config.RoleEdge, to
		if c.RemoteName == "" {
			c.RemoteName = "hub"
		}
		return nil
	})
}

// sshBlock leaves in ~/.ssh/config the block of a hub, or none.
func (m *handover) sshBlock(hub config.Hub) error {
	dir := filepath.Join(filepath.Dir(m.own), ".ssh")
	if hub.Host != "" {
		return errors.Join(os.MkdirAll(dir, 0o700), writeSSHConfig(dir, &config.Config{Hub: hub}))
	}
	file := filepath.Join(dir, "config")
	if b, err := os.ReadFile(file); err != nil || !strings.Contains(string(b), blockStart) {
		return nil
	}
	return removeSSHBlock(file)
}

// restore puts the hub back. What the edge made meanwhile under the same names is kept apart too. A failure leaves the record, so
// it can be run again.
func (m *handover) restore(ctx context.Context) error {
	move := m.env.Config.Move
	later := "edge-" + time.Now().Format("20060102-150405")
	for _, root := range []string{filepath.FromSlash(m.lay.Home), m.own} {
		for _, name := range hubFolders {
			saved, current := filepath.Join(root, move.Aside, name), filepath.Join(root, name)
			if !exists(saved) {
				continue
			}
			if err := moveIfThere(current, filepath.Join(root, later, name)); err != nil {
				return err
			}
			if err := moveIfThere(saved, current); err != nil {
				return err
			}
		}
		_ = os.Remove(filepath.Join(root, move.Aside)) // only when it is empty
	}
	if err := m.sshBlock(move.PrevHub); err != nil {
		return err
	}
	err := m.env.Config.Update(func(c *config.Config) error {
		c.Role, c.Hub = config.RoleHub, move.PrevHub
		return nil
	})
	if err != nil {
		return err
	}
	if len(move.Admitted) > 0 {
		if m.sys == nil {
			return errors.New("this system cannot open the SSH server that was closed")
		}
		if _, err := m.sys.PowerShell(ctx, openSSH(move.SSHPort, move.Admitted)); err != nil {
			return fmt.Errorf("could not open SSH again: %w", err)
		}
	}
	return m.env.Config.Update(func(c *config.Config) error { c.Move = config.Move{Hub: move.Hub}; return nil })
}

func moveIfThere(from, to string) error {
	if !exists(from) {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(to), 0o700); err != nil {
		return err
	}
	return fsx.RenameRetry(from, to)
}

func (m *handover) undo(ctx context.Context, unreachable error, dry, yes bool) error {
	out, move := m.env.Stdout, m.env.Config.Move
	fmt.Fprintf(out, "This machine becomes a hub again, with what it held when it stopped being one.\n")
	if len(move.Admitted) > 0 {
		fmt.Fprintf(out, "Its SSH server starts and the firewall admits %s.\n", strings.Join(move.Admitted, ", "))
	}
	var made []string
	err := unreachable
	if err == nil {
		made, err = m.madeThere(ctx)
	}
	switch {
	case err != nil:
		fmt.Fprintf(out, "\nThe new hub (%s) could not be asked what was done on it since then: %s\n", move.Hub.Host, fault.Line(err))
	case len(made) > 0:
		fmt.Fprintf(out, "\nThis stays on the new hub (%s) and does NOT come back:\n  %s\n", move.Hub.Host, strings.Join(made, "\n  "))
	default:
		fmt.Fprintln(out, "\nThe new hub holds no repo, project or mailbox item that this one lacks.")
	}
	if dry {
		fmt.Fprintln(out, "\nNothing was changed (-dry-run).")
		return nil
	}
	if !yes && !prompt.Confirm(m.env.Stdin, m.env.Stdout, "\nContinue?") {
		return errors.New("cancelled: nothing was changed")
	}
	return m.restore(ctx)
}

// madeThere lists what the new hub holds and this one does not, or holds different.
func (m *handover) madeThere(ctx context.Context) ([]string, error) {
	var st hubState
	if err := m.hub.call(ctx, m.env, moveStateOp, stateArgs{}, &st); err != nil {
		return nil, err
	}
	repos, err := bridgeRefs(ctx, m.lay.Repos)
	if err != nil {
		return nil, err
	}
	var list []string
	for _, name := range slices.Sorted(maps.Keys(st.Repos)) {
		ours, known := repos[name]
		var refs []string
		for _, ref := range slices.Sorted(maps.Keys(st.Repos[name])) {
			if !strings.HasPrefix(ref, "refs/gitsi/") && ours[ref] != st.Repos[name][ref] {
				refs = append(refs, strings.TrimPrefix(ref, "refs/heads/"))
			}
		}
		if !known {
			list = append(list, "repo "+name+": only there")
		} else if len(refs) > 0 {
			list = append(list, "repo "+name+": "+strings.Join(refs, ", "))
		}
	}
	root := filepath.Join(filepath.FromSlash(m.lay.Home), m.env.Config.Move.Aside, "devstack")
	if !exists(root) { // it was not set aside (GITSI_DEVSTACK_HOME, or a -finish that was cut)
		root = devstack.Root(m.lay.Home)
	}
	registered, err := devstack.Registered(root)
	if err != nil {
		return nil, err
	}
	for _, name := range slices.Sorted(maps.Keys(st.Projects)) {
		if registered[name] != st.Projects[name] {
			list = append(list, "project "+name+": another registered revision")
		}
	}
	if st.Mail > 0 {
		list = append(list, fmt.Sprintf("mailbox: %d waiting items", st.Mail))
	}
	return list, nil
}

// dialHandoverHub is dialNewHub. A variable for tests.
var dialHandoverHub = dialNewHub

// handoverCmd is `setup move -finish` and `setup move -undo`.
func handoverCmd(ctx context.Context, env *module.Env, platform string, isAdmin func() bool, undo, dry, yes bool) error {
	move := env.Config.Move
	switch {
	case undo && move.Aside == "":
		return errors.New("there is nothing to undo: this machine did not hand its hub over")
	case !undo && move.Aside != "" && env.Config.Role == config.RoleHub:
		return errors.New("an earlier -finish was cut: run first gitsi setup move -undo")
	case !undo && env.Config.Role != config.RoleHub:
		return errors.New("this machine is not a hub")
	case !undo && move.Hub.Host == "":
		return errors.New("copy this hub first: gitsi setup move -host <new-hub-ip> -user <user-on-it>")
	}
	var sys System
	if platform == "windows" {
		if sys = (realSystem{out: env.Stdout}); !dry && !isAdmin() {
			return errors.New("this needs administrator rights: open PowerShell as Administrator (or use -dry-run to see what it would do)")
		}
	}
	h := move.Hub
	hub, err := dialHandoverHub(ctx, env, h.Host, h.User, h.Port, h.KeyFile, !undo)
	if err != nil && (!undo || ctx.Err() != nil) {
		return err
	}
	m, merr := newHandover(env, hub, sys)
	if merr != nil {
		return merr
	}
	if undo {
		if err := m.undo(ctx, err, dry, yes); err != nil || dry {
			return err
		}
		_ = policy.Audit(env.Config.Policy, "setup.move-undo", h.User+"@"+h.Host)
		fmt.Fprintf(env.Stdout, "\nDone. This machine is a hub again.\nOn each edge that changed: gitsi setup edge -host <this-machine-ip> -user %s\n", os.Getenv("USERNAME"))
		return nil
	}
	if err := m.finish(ctx, dry, yes); err != nil || dry {
		return err
	}
	_ = policy.Audit(env.Config.Policy, "setup.move-finish", h.User+"@"+h.Host)
	m.nextSteps()
	return nil
}

// nextSteps says what is left to do by hand after -finish.
func (m *handover) nextSteps() {
	out, h, port := m.env.Stdout, m.env.Config.Hub, ""
	if h.Port != 0 {
		port = fmt.Sprintf(" -port %d", h.Port)
	}
	fmt.Fprintf(out, "\nDone. This machine is now an edge of %s@%s.\n", h.User, h.Host)
	fmt.Fprintf(out, "  On each other edge:     gitsi setup edge -host %s -user %s%s\n", h.Host, h.User, port)
	var off []string
	for _, f := range []policy.Feature{policy.Send, policy.Take, policy.Services, policy.Exec} {
		if policy.Check(m.env.Config.Policy, f) != nil {
			off = append(off, "gitsi policy set "+string(f)+" on")
		}
	}
	if len(off) > 0 {
		fmt.Fprintf(out, "  Optional features, off: %s\n", strings.Join(off, "; "))
	}
	if policy.Check(m.env.Config.Policy, policy.Clip) == nil { // the one feature a hub needs on too, and it is not turned on for it
		fmt.Fprintln(out, "  Shared clipboard: the new hub needs it on too. There: gitsi policy set clip on")
	}
	fmt.Fprintf(out, "  Clones on this machine with a remote in %s still push there. In each one:\n    git remote set-url <remote> %s:%s/<repo>.git\n", m.lay.Repos, h.HostAlias(), strings.TrimRight(m.hub.lay.Repos, "/"))
	fmt.Fprintln(out, "  If the tray is open, close it and open it again.\n  To go back:             gitsi setup move -undo")
}
