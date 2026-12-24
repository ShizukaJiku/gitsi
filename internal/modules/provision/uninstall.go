package provision

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/desktop"
	"github.com/ShizukaJiku/gitsi/internal/dockercli"
	"github.com/ShizukaJiku/gitsi/internal/layout"
	"github.com/ShizukaJiku/gitsi/internal/machines"
	"github.com/ShizukaJiku/gitsi/internal/mailbox"
	"github.com/ShizukaJiku/gitsi/internal/module"
	"github.com/ShizukaJiku/gitsi/internal/prompt"
	"github.com/ShizukaJiku/gitsi/internal/transport"
	"github.com/ShizukaJiku/gitsi/internal/watch"
	"github.com/ShizukaJiku/gitsi/internal/winps"
)

// uninstaller holds everything uninstall touches, so tests can point it at temporary places.
type uninstaller struct {
	userOnly                 bool // Unix setup leaves SSH server, PATH and desktop settings to the operator.
	cfg                      *config.Config
	home, cache, programData string // user profile, %LOCALAPPDATA%, C:\ProgramData
	sys                      System
	admin                    bool
	pathKey, self            string // account PATH registry key; the running binary
	docker                   dockercli.Runner
	removeLogon              func() error
	removeCompletion         func(context.Context) error
}

type step struct {
	what string
	do   func(context.Context) error
}

// steps lists what there is to remove on THIS machine. needsAdmin is true when the hub's sshd changes are among them.
// Repos, devstack working copies, received files and git remotes are never removed: they hold the user's work.
func (u uninstaller) steps() (list []step, needsAdmin bool) {
	add := func(what string, do func(context.Context) error) { list = append(list, step{what, do}) }
	own := filepath.Join(u.home, ".gitsi")
	// an edge may have a hub's folders too: a copy of the hub's, or what was set aside when it stopped being the hub
	lay := layout.ForHub(u.cfg, u.home)
	hubHome := filepath.FromSlash(lay.Home)
	keep, _ := filepath.Glob(filepath.FromSlash(lay.Repos) + "*")
	for _, root := range []string{own, hubHome} {
		copies, _ := filepath.Glob(filepath.Join(root, "devstack*", "*", "worktrees"))
		aside, _ := filepath.Glob(filepath.Join(root, "*", "devstack", "*", "worktrees")) // set aside by setup move
		keep = append(append(keep, copies...), aside...)
	}
	within := func(dir, p string) bool {
		rel, err := filepath.Rel(dir, p)
		return err == nil && filepath.IsLocal(rel)
	}
	var remove func(p string)
	remove = func(p string) {
		if _, err := os.Lstat(p); err != nil {
			return
		}
		if slices.ContainsFunc(keep, func(k string) bool { return within(k, p) }) {
			return
		}
		// what holds something that stays (the running binary cannot be deleted either) loses everything around it
		if within(p, u.self) || slices.ContainsFunc(keep, func(k string) bool { return within(p, k) }) {
			entries, _ := os.ReadDir(p) // empty for the binary itself
			for _, e := range entries {
				remove(filepath.Join(p, e.Name()))
			}
			return
		}
		add("delete "+p, func(context.Context) error { return os.RemoveAll(p) })
	}

	if !u.userOnly {
		// first the other processes: the tray holds the binary and would write its files again
		add("close the other gitsi processes (tray, tunnels, sessions)", func(ctx context.Context) error {
			_, err := u.sys.PowerShell(ctx, fmt.Sprintf(`Get-Process -Name gitsi -ErrorAction SilentlyContinue | Where-Object { $_.Id -ne %d } | Stop-Process -Force`, os.Getpid()))
			return err
		})
		add("remove the logon entry of the tray, if any", func(context.Context) error { return u.removeLogon() })
		add("remove tab completion from the PowerShell profiles", u.removeCompletion)

		clientDir := filepath.Join(u.cache, "gitsi", "docker", dockercli.Dir)
		dirs := []string{filepath.Join(u.cache, "gitsi", "bin"), filepath.Join(u.home, ".gitsi", "bin"), clientDir}
		if hubHome != own || u.cfg.Role == config.RoleHub {
			dirs = append(dirs, hubHome)
		}
		add("remove from the account's PATH: "+strings.Join(dirs, ", "), func(ctx context.Context) error {
			for _, d := range dirs {
				if _, err := u.sys.PowerShell(ctx, dockercli.RemovePathScript(u.pathKey, d)); err != nil {
					return err
				}
			}
			return nil
		})

		if _, err := os.Stat(clientDir); err == nil { // 'gitsi docker' ran here
			add("remove the docker context "+dockercli.ContextName+" and the plugins gitsi installed", func(ctx context.Context) error {
				docker := filepath.Join(clientDir, "docker.exe")
				if out, err := u.docker(ctx, docker, "context", "show"); err == nil && strings.TrimSpace(out) == dockercli.ContextName {
					if _, err := u.docker(ctx, docker, "context", "use", "default"); err != nil {
						return err
					}
				}
				if out, err := u.docker(ctx, docker, "context", "rm", "-f", dockercli.ContextName); err != nil {
					return fmt.Errorf("docker context rm: %w %s", err, strings.TrimSpace(out))
				}
				for _, f := range dockercli.Files[1:] {
					if err := removeIfThere(filepath.Join(u.home, ".docker", filepath.FromSlash(f.Rel))); err != nil {
						return err
					}
				}
				return nil
			})
		}

	}
	sshDir := filepath.Join(u.home, ".ssh")
	sshConfig := filepath.Join(sshDir, "config")
	if b, err := os.ReadFile(sshConfig); err == nil && strings.Contains(string(b), blockStart) {
		add("remove gitsi's block from "+sshConfig, func(context.Context) error { return removeSSHBlock(sshConfig) })
	}
	if h := u.cfg.Hub; h.Host != "" {
		known := filepath.Join(sshDir, "known_hosts")
		name := transport.HostKeyName(h.Host, h.Port)
		if _, err := os.Stat(known); err == nil {
			add("forget the hub's host key ("+name+") in "+known, func(ctx context.Context) error {
				_, err := u.sys.Run(ctx, "ssh-keygen", "-R", name, "-f", known)
				return err
			})
		}
	}
	add("remove the rules gitsi left in your git configuration for clones that followed the hub, if any", func(ctx context.Context) error {
		return dropCloneRules(ctx, u.cfg, u.home)
	})
	remove(filepath.Join(sshDir, "gitsi_ed25519"))
	remove(filepath.Join(sshDir, "gitsi_ed25519.pub"))

	if !u.userOnly {
		hub, admin := u.hubSteps()
		needsAdmin = admin
		list = append(list, hub...)
	}

	if hubHome != own { // a folder the user chose: only what gitsi creates there
		for _, n := range []string{"mailbox", "jobs", "work", "mirror", "clip", "watch", "devstack", "devstack.reserve", "devstack.edge", "before-move", machines.Folder, "docker-ssh", dockercli.Dir, ".cleanup", layout.BinaryName} {
			remove(filepath.Join(hubHome, n))
		}
		for _, pattern := range []string{layout.BinaryName + ".old-*", "devstack.before-*", "devstack.reserve.before-*", "gateway.reserve.before-*", "mailbox.before-*"} {
			old, _ := filepath.Glob(filepath.Join(hubHome, pattern))
			for _, p := range old {
				remove(p)
			}
		}
		// bin may be a folder of the user's: only the per-platform gitsi update -publish put there, then what is left empty
		bin := filepath.Join(hubHome, "bin")
		if published, _ := filepath.Glob(filepath.Join(bin, "*-*", "gitsi*")); len(published) > 0 {
			for _, p := range published {
				remove(p)
			}
			add("delete the folders under "+bin+" that are left empty", func(context.Context) error {
				dirs, _ := filepath.Glob(filepath.Join(bin, "*-*"))
				for _, d := range dirs {
					_ = os.Remove(d) // only an empty folder is removed
				}
				_ = os.Remove(bin)
				return nil
			})
		}
	}
	remove(filepath.Join(u.cache, "gitsi"))
	remove(own)
	return list, needsAdmin
}

// hubSteps undoes 'setup hub'. sshd is left stopped: the configuration from before gitsi may accept passwords.
func (u uninstaller) hubSteps() (list []step, needsAdmin bool) {
	// any block of ours, whatever the wording after the name: a hub set up by another version must not be left open
	cfgPath := filepath.Join(u.programData, "ssh", "sshd_config")
	current, err := u.sys.ReadFile(cfgPath)
	if err != nil || !strings.Contains(string(current), "# --- gitsi (") {
		return nil, false
	}
	stopped := false
	list = append(list, step{"stop the sshd service and set it to manual start", func(ctx context.Context) error {
		_, err := u.sys.PowerShell(ctx, `$ErrorActionPreference = 'Stop'
Stop-Service sshd
Set-Service -Name sshd -StartupType Manual`)
		stopped = err == nil
		return err
	}})
	list = append(list,
		step{"remove the gitsi-ssh firewall rule", func(ctx context.Context) error {
			_, err := u.sys.PowerShell(ctx, `Get-NetFirewallRule -Name 'gitsi-ssh*' -ErrorAction SilentlyContinue | Where-Object { $_.Name -eq 'gitsi-ssh' } | Remove-NetFirewallRule`)
			return err
		}},
		step{"restore SSH's default shell", func(ctx context.Context) error {
			_, err := u.sys.PowerShell(ctx, `if ((Get-Item -Path 'HKLM:\SOFTWARE\OpenSSH*').Property -contains 'DefaultShell') { Remove-ItemProperty -Path 'HKLM:\SOFTWARE\OpenSSH' -Name DefaultShell }`)
			return err
		}})
	self := os.Getenv("USERNAME")
	files := []struct{ path, user string }{ // user "": the Administrators group's
		{filepath.Join(u.programData, "ssh", "administrators_authorized_keys"), ""}, {filepath.Join(u.home, ".ssh", "authorized_keys"), self}}
	if user, err := admittedUser(u.sys, u.programData); err == nil && !strings.EqualFold(user, self) { // setup hub -user named another
		files = append(files, struct{ path, user string }{AuthorizedKeysPath(false, u.programData, user), user})
	}
	for _, f := range files {
		p := f.path
		// a file that cannot be read without administrator rights is still listed: the step reads it again
		b, err := u.sys.ReadFile(p)
		if _, found := withoutGitsiKeys(string(b)); errors.Is(err, fs.ErrNotExist) || (err == nil && !found) {
			continue
		}
		list = append(list, step{"remove the keys gitsi generated from " + p, func(ctx context.Context) error {
			b, err := u.sys.ReadFile(p)
			if err != nil {
				return err
			}
			kept, found := withoutGitsiKeys(string(b))
			if !found {
				return nil
			}
			if err := u.sys.WriteFile(p, []byte(kept)); err != nil {
				return err
			}
			return restrictKeys(ctx, u.sys, p, f.user, f.user == "")
		}})
	}
	// the last one: gitsi's block in it is how the next run knows that there is something left to undo
	bak := cfgPath + ".gitsi.bak"
	if original, err := u.sys.ReadFile(bak); err == nil {
		list = append(list, step{"restore sshd_config as it was before gitsi (" + bak + ")", func(context.Context) error {
			if !stopped {
				return errors.New("not done, because sshd still runs and that configuration may accept passwords")
			}
			if err := u.sys.WriteFile(cfgPath, original); err != nil {
				return err
			}
			// left behind, the next setup would keep it and a later uninstall would undo every change made in between
			return removeIfThere(bak)
		}})
	}
	return list, true
}

// withoutGitsiKeys drops the keys whose comment is the one sshKeygen sets; any other line stays as it was.
func withoutGitsiKeys(text string) (kept string, found bool) {
	var lines []string
	for _, l := range strings.SplitAfter(text, "\n") {
		if f := strings.Fields(l); len(f) >= 3 && f[len(f)-1] == "gitsi" {
			found = true
			continue
		}
		lines = append(lines, l)
	}
	return strings.Join(lines, ""), found
}

func removeIfThere(p string) error {
	if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// removeSSHBlock drops the marked block and keeps the rest. Without the closing marker it changes nothing.
func removeSSHBlock(file string) error {
	b, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	var kept []string
	inside := false
	for _, l := range strings.Split(strings.ReplaceAll(string(b), "\r\n", "\n"), "\n") {
		switch {
		case strings.HasPrefix(l, blockStart):
			inside = true
		case inside && strings.HasPrefix(l, blockEnd):
			inside = false
		case !inside:
			kept = append(kept, l)
		}
	}
	if inside {
		return fmt.Errorf("%s: gitsi's block has no closing line %q: remove it by hand", file, blockEnd)
	}
	return writeOwnOnly(file, []byte(strings.Join(kept, "\n")))
}

// unsent warns about what `gitsi send` left waiting for the hub: it is deleted with the rest, and there may be no other copy.
func (u uninstaller) unsent() string {
	items, err := (&mailbox.Store{Root: filepath.Join(u.home, ".gitsi", "unsent")}).List(mailbox.Outbox)
	switch {
	case err != nil:
		return fmt.Sprintf("Warning: what waits here to be sent is deleted too, and it could not be read: %v", err)
	case len(items) == 0:
		return ""
	}
	return fmt.Sprintf("Warning: %d not sent yet, deleted too: the oldest is %s. See them: gitsi send -queued -list. Send them first: gitsi send -queued", len(items), watch.Printable(items[0].Name, 100))
}

func (u uninstaller) run(ctx context.Context, env *module.Env, dry, yes bool) error {
	list, needsAdmin := u.steps()
	fmt.Fprintln(env.Stdout, "gitsi uninstall would, on this machine:")
	for _, s := range list {
		fmt.Fprintln(env.Stdout, "  - "+s.what)
	}
	fmt.Fprintln(env.Stdout, "It keeps: repos, devstack working copies, git remotes, Downloads\\gitsi, other keys in authorized_keys, custom keys and Docker containers, networks and volumes.")
	if warning := u.unsent(); warning != "" {
		fmt.Fprintln(env.Stdout, warning)
	}
	if dry {
		return nil
	}
	if needsAdmin && !u.admin {
		return errors.New("uninstalling a hub needs administrator rights: open PowerShell as Administrator (nothing was changed)")
	}
	if !yes {
		if !prompt.Confirm(env.Stdin, env.Stderr, "This cannot be undone. Continue?") {
			return errors.New("cancelled: nothing was changed")
		}
	}
	var failed []error
	for _, s := range list {
		if err := s.do(ctx); err != nil {
			failed = append(failed, fmt.Errorf("%s: %w", s.what, err))
		}
	}
	if u.self != "" && u.userOnly {
		fmt.Fprintf(env.Stdout, "The executable remains at %s. Remove it with the tool you used to install it.\n", u.self)
	} else if u.self != "" {
		fmt.Fprintf(env.Stdout, "A running program cannot delete itself. To finish:\n  Remove-Item -LiteralPath %s\n", winps.Quote(u.self))
	}
	if u.userOnly && u.cfg.Role == config.RoleHub {
		fmt.Fprintln(env.Stdout, "SSH server settings and authorized keys were left unchanged.")
	} else if u.cfg.Role == config.RoleHub {
		fmt.Fprintln(env.Stdout, "Check the keys left in authorized_keys before using sshd again.")
	} else {
		fmt.Fprintln(env.Stdout, "On the hub, remove this machine's public key from authorized_keys.")
	}
	return errors.Join(failed...)
}

// uninstallCmd is `gitsi uninstall`.
func (m mod) uninstallCmd(ctx context.Context, env *module.Env, args []string) error {
	flags := module.NewFlagSet("uninstall", env.Stderr)
	dry := flags.Bool("dry-run", false, "show what it would remove without changing anything")
	yes := flags.Bool("yes", false, "do not ask for confirmation")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() > 0 {
		return errors.New("usage: gitsi uninstall [-dry-run] [-yes]")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	cache, err := os.UserCacheDir()
	if err != nil {
		return err
	}
	programData := os.Getenv("ProgramData")
	if programData == "" {
		programData = `C:\ProgramData`
	}
	self, _ := os.Executable()
	u := uninstaller{
		userOnly: runtime.GOOS != "windows",
		self:     self,
		cfg:      env.Config, home: home, cache: cache, programData: programData,
		sys: realSystem{out: env.Stdout}, admin: IsAdmin(), pathKey: dockercli.UserPathKey, docker: dockercli.ExecRunner,
		removeLogon:      desktop.Autostart{Key: desktop.RunKey, Name: desktop.WatchEntry}.Remove,
		removeCompletion: m.removeCompletion,
	}
	return u.run(ctx, env, *dry, *yes)
}
