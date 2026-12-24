package provision

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/desktop"
	"github.com/ShizukaJiku/gitsi/internal/fsx"
	"github.com/ShizukaJiku/gitsi/internal/layout"
	"github.com/ShizukaJiku/gitsi/internal/module"
	"github.com/ShizukaJiku/gitsi/internal/policy"
	"github.com/ShizukaJiku/gitsi/internal/procx"
	"github.com/ShizukaJiku/gitsi/internal/progress"
	"github.com/ShizukaJiku/gitsi/internal/safe"
)

// `gitsi config` shows and changes the configuration without editing the JSON by hand. Values are validated as during setup,
// and those that affect the connection (host, user, port, key, alias) also regenerate the ~/.ssh/config block git uses: that way
// there are no two sources of truth drifting apart.

type setting struct {
	name    string
	summary string
	get     func(*config.Config) string
	set     func(*config.Config, string) error
	ssh     bool // affects the ~/.ssh/config block
	// hubOnly: decided by the hub (its folder layout); on an edge it is not configured but discovered.
	hubOnly bool
}

func settings() []setting {
	return []setting{
		{"hub.host", "hub IP or name", func(c *config.Config) string { return c.Hub.Host },
			func(c *config.Config, v string) error {
				if err := safe.Host(v); err != nil {
					return err
				}
				c.Hub.Host = v
				return nil
			}, true, false},
		{name: "hub.addresses", summary: "every address of a hub that changes network, separated by commas", get: func(c *config.Config) string { return strings.Join(c.Hub.Addresses, ",") },
			set: func(c *config.Config, v string) error {
				var list []string
				for a := range strings.SplitSeq(v, ",") {
					if a = strings.TrimSpace(a); a == "" {
						continue
					}
					if err := safe.Host(a); err != nil {
						return err
					}
					list = union(list, a)
				}
				c.Hub.Addresses = list
				return nil
			}},
		{"hub.tunnel_host", "(edge) host of a tunnel to the hub, used when no address answers (empty: none)", func(c *config.Config) string { return c.Hub.TunnelHost },
			func(c *config.Config, v string) error {
				if v != "" {
					if err := safe.Host(v); err != nil {
						return err
					}
				}
				c.Hub.TunnelHost = v
				return nil
			}, true, false},
		{"hub.tunnel_command", "(edge) command ssh runs to reach the tunnel (ProxyCommand: %h, %p)", func(c *config.Config) string { return c.Hub.TunnelCommand },
			func(c *config.Config, v string) error {
				if err := config.ValidTunnelCommand(v); err != nil {
					return err
				}
				c.Hub.TunnelCommand = v
				return nil
			}, true, false},
		{"hub.user", "user on the hub", func(c *config.Config) string { return c.Hub.User },
			func(c *config.Config, v string) error {
				if err := safe.Name("user", v); err != nil {
					return err
				}
				c.Hub.User = v
				return nil
			}, true, false},
		{"hub.port", "hub's SSH port (0 = 22)", func(c *config.Config) string { return strconv.Itoa(c.Hub.Port) },
			func(c *config.Config, v string) error {
				n, err := strconv.Atoi(v)
				if err != nil || n < 0 || n > 65535 {
					return fmt.Errorf("invalid port: %q (0-65535)", v)
				}
				c.Hub.Port = n
				return nil
			}, true, false},
		{"hub.key_file", "private key this machine uses", func(c *config.Config) string { return c.Hub.KeyFile },
			func(c *config.Config, v string) error {
				if v == "" {
					return errors.New("invalid key path: it is empty")
				}
				if err := config.ValidKeyPath(v); err != nil {
					return err
				}
				c.Hub.KeyFile = v
				return nil
			}, true, false},
		{"hub.alias", "SSH alias git uses", func(c *config.Config) string { return c.Hub.Alias },
			func(c *config.Config, v string) error {
				if err := safe.Name("alias", v); err != nil {
					return err
				}
				c.Hub.Alias = v
				return nil
			}, true, false},
		{name: "home", summary: "(hub) gitsi's root: binary, mailbox and jobs", get: func(c *config.Config) string { return c.Home },
			set: func(c *config.Config, v string) error {
				if err := safe.Path("home", v); err != nil {
					return err
				}
				c.Home = v
				return nil
			}, hubOnly: true},
		{name: "repos_dir", summary: "(hub) folder of the bridge repos (default <home>/repos)", get: func(c *config.Config) string { return c.ReposDir },
			set: func(c *config.Config, v string) error {
				if err := safe.Path("repos_dir", v); err != nil {
					return err
				}
				c.ReposDir = v
				return nil
			}, hubOnly: true},
		{"watch.auto_update", "(edge) watch installs the hub's new version on its own: on | off", func(c *config.Config) string { return progress.OnOff(c.Watch.AutoUpdate) },
			func(c *config.Config, v string) error { return setOnOff(&c.Watch.AutoUpdate, v) }, false, false},
		{"watch.auto_take", "(edge) folder where watch receives on its own what reaches the outbox, or off", func(c *config.Config) string { return orOff(c.Watch.AutoTake) },
			func(c *config.Config, v string) error {
				if v == "off" || v == "" {
					c.Watch.AutoTake = ""
					return nil
				}
				if !filepath.IsAbs(v) || strings.ContainsAny(v, "\r\n") {
					return fmt.Errorf(`watch.auto_take: give a folder with a full path (e.g. C:\Users\me\Downloads\gitsi) or off: %q`, v)
				}
				c.Watch.AutoTake = v
				return nil
			}, false, false},
		{"watch.report", "(edge) watch leaves each reaction's result in the hub's inbox: on | off", func(c *config.Config) string { return progress.OnOff(c.Watch.Report) },
			func(c *config.Config, v string) error { return setOnOff(&c.Watch.Report, v) }, false, false},
		{"watch.auto_fetch", "(edge) watch fetches (git fetch) its folder's repo when it changes on the hub: on | off", func(c *config.Config) string { return progress.OnOff(c.Watch.AutoFetch) },
			func(c *config.Config, v string) error { return setOnOff(&c.Watch.AutoFetch, v) }, false, false},
		{"watch.notify", "(edge) watch -tray shows a notification when a devstack debug finishes or fails, or a build proxy ends: on | off", func(c *config.Config) string { return progress.OnOff(c.Watch.Notify) },
			func(c *config.Config, v string) error { return setOnOff(&c.Watch.Notify, v) }, false, false},
		{"watch.mirror", "(edge) watch keeps the origin branches mirrored on the bridge up to date: on | off", func(c *config.Config) string { return progress.OnOff(c.Watch.Mirror) },
			func(c *config.Config, v string) error { return setOnOff(&c.Watch.Mirror, v) }, false, false},
		{"watch.menu_hotkey", "hotkey that opens the tray menu of watch -tray (e.g. ctrl+shift+alt+g)", func(c *config.Config) string { return c.Watch.MenuHotkeyOrDefault() },
			func(c *config.Config, v string) error {
				return setHotkey(&c.Watch.MenuHotkey, v, config.DefaultMenuHotkey)
			}, false, false},
		{"mailbox.shared", "(hub) what any machine sends reaches every other one (or those given with send -to), and each takes it for itself: on | off", func(c *config.Config) string { return progress.OnOff(c.Mailbox.Shared) },
			func(c *config.Config, v string) error { return setOnOff(&c.Mailbox.Shared, v) }, false, false},
		{"clip.hotkey", "hotkey that sends what is copied to the other machine (e.g. ctrl+shift+alt+c)", func(c *config.Config) string { return c.Clip.HotkeyOrDefault() },
			func(c *config.Config, v string) error { return setHotkey(&c.Clip.Hotkey, v, config.DefaultClipHotkey) }, false, false},
		{"clip.auto", "send every copy to the other machine, not only on the hotkey: on | off", func(c *config.Config) string { return progress.OnOff(c.Clip.Auto) },
			func(c *config.Config, v string) error { return setOnOff(&c.Clip.Auto, v) }, false, false},
		{"clip.max_size_mb", fmt.Sprintf("largest clipboard item sent or accepted, in MB (1-%d)", config.MaxClipSizeMB),
			func(c *config.Config) string { return strconv.FormatInt(c.Clip.MaxBytes()>>20, 10) },
			func(c *config.Config, v string) error {
				n, err := strconv.Atoi(v)
				if err != nil || n < 1 || n > config.MaxClipSizeMB {
					return fmt.Errorf("clip.max_size_mb: give a number of MB from 1 to %d: %q", config.MaxClipSizeMB, v)
				}
				c.Clip.MaxSizeMB = n
				return nil
			}, false, false},
		{"remote_name", "name of the bridge remote in your repos", func(c *config.Config) string { return c.RemoteName },
			func(c *config.Config, v string) error {
				if err := safe.Name("remote_name", v); err != nil {
					return err
				}
				c.RemoteName = v
				return nil
			}, false, false},
	}
}

// setHotkey keeps a valid hotkey; the default one is stored as "".
func setHotkey(to *string, v, def string) error {
	if _, _, err := desktop.ParseHotkey(v); err != nil {
		return err
	}
	*to = strings.ToLower(strings.ReplaceAll(v, " ", ""))
	if *to == def {
		*to = ""
	}
	return nil
}

func findSetting(name string) (setting, bool) {
	for _, s := range settings() {
		if s.name == name {
			return s, true
		}
	}
	return setting{}, false
}

func keyNames() string {
	var n []string
	for _, s := range settings() {
		n = append(n, s.name)
	}
	return strings.Join(n, ", ")
}

// shownEnv are the GITSI_ variables whose value config show -v prints; any other one set is named without its value, since it
// may carry something private.
var shownEnv = map[string]bool{"GITSI_VERBOSE": true, "GITSI_QUIET": true, "GITSI_DEVSTACK_PARALLEL": true}

// writeEffective tells, on stderr, the value each setting takes on this machine and where it comes from, and which GITSI_
// variables are set: two machines that behave differently can be compared without guessing.
func writeEffective(env *module.Env) {
	def := config.Default()
	fmt.Fprintf(env.Stderr, "\nEffective values (role %s):\n", env.Config.Role)
	for _, s := range settings() {
		if s.hubOnly && env.Config.Role != config.RoleHub {
			continue
		}
		source := "file"
		if s.get(env.Config) == s.get(def) {
			source = "default"
		}
		fmt.Fprintf(env.Stderr, "  %-18s %-30q %s\n", s.name, s.get(env.Config), source)
	}
	var vars []string
	for _, kv := range os.Environ() {
		k, v, _ := strings.Cut(kv, "=")
		if !strings.HasPrefix(strings.ToUpper(k), "GITSI_") {
			continue
		}
		if !shownEnv[strings.ToUpper(k)] {
			v = "(set; value not shown)"
		}
		vars = append(vars, fmt.Sprintf("  %s=%s", k, v))
	}
	if len(vars) > 0 {
		slices.Sort(vars)
		fmt.Fprintln(env.Stderr, "Environment:\n"+strings.Join(vars, "\n"))
	}
}

const configUsage = "usage: gitsi config [show] | get <key> | set <key> <value> | path"

func configCmd(_ context.Context, env *module.Env, args []string) error {
	if len(args) == 0 || args[0] == "show" {
		b, err := json.MarshalIndent(env.Config, "", "  ")
		if err != nil {
			return err
		}
		fmt.Fprintln(env.Stdout, string(b))
		if env.Verbose {
			writeEffective(env)
		}
		return nil
	}
	switch args[0] {
	case "path":
		p, err := config.Path()
		if err != nil {
			return err
		}
		fmt.Fprintln(env.Stdout, p)
		return nil
	case "get":
		if len(args) != 2 {
			return errors.New(configUsage)
		}
		s, ok := findSetting(args[1])
		if !ok {
			return fmt.Errorf("unknown key %q. Keys: %s", args[1], keyNames())
		}
		if s.hubOnly && env.Config.Role != config.RoleHub {
			fmt.Fprintln(env.Stdout, "(decided by the hub: 'gitsi check' shows its layout)")
			return nil
		}
		fmt.Fprintln(env.Stdout, s.get(env.Config))
		return nil
	case "set":
		if len(args) != 3 {
			return errors.New(configUsage)
		}
		return setSetting(env, args[1], args[2])
	}
	return errors.New(configUsage)
}

func setSetting(env *module.Env, key, value string) error {
	if key == "role" {
		return errors.New("the role is not changed here: use 'gitsi setup edge' or 'gitsi setup hub'")
	}
	s, ok := findSetting(key)
	if !ok {
		return fmt.Errorf("unknown key %q. Keys: %s", key, keyNames())
	}
	if s.hubOnly && env.Config.Role != config.RoleHub {
		return fmt.Errorf("%s is decided by the hub (its folder layout): run 'gitsi config set %s <path>' on the hub; the edges discover it on their own", key, key)
	}
	if key == "mailbox.shared" && env.Config.Role != config.RoleHub {
		return errors.New("mailbox.shared is decided by the hub, so every machine agrees: run 'gitsi config set mailbox.shared on' on the hub")
	}
	var old string
	if err := env.Config.Update(func(c *config.Config) error {
		old = s.get(c)
		before := c.Hub
		err := s.set(c, value)
		if !usesAddress(before, c.Hub.Host) || c.Hub.User != before.User || portOr22(c.Hub.Port) != portOr22(before.Port) {
			c.Hub.Pairing = rand.Text()
		}
		return err
	}); err != nil {
		return err
	}
	fmt.Fprintf(env.Stdout, "%s: %q -> %q\n", key, old, s.get(env.Config))

	if s.hubOnly {
		home, _ := os.UserHomeDir()
		lay := layout.ForHub(env.Config, home)
		fmt.Fprintln(env.Stdout, "This hub's new layout: repos "+lay.Repos+" | mailbox "+lay.Mailbox+" | gitsi "+lay.Binary)
		fmt.Fprintln(env.Stdout, "The edges discover it on their own (up to 10 min because of their cache). Move your existing folders to the new paths and run 'gitsi update -publish'.")
	}
	if key == "mailbox.shared" {
		if env.Config.Mailbox.Shared {
			fmt.Fprintln(env.Stdout, "What any machine sends now reaches every other one; 'gitsi send -to hub' (or -to user@machine) narrows it. Each machine takes an item for itself.")
		} else {
			fmt.Fprintln(env.Stdout, "What an edge sends goes to the hub again, and what the hub leaves reaches every edge. Items already addressed stay until taken.")
		}
		_ = policy.Audit(env.Config.Policy, "config.mailbox.shared", progress.OnOff(env.Config.Mailbox.Shared))
	}
	if key == "watch.notify" {
		if env.Config.Watch.Notify {
			fmt.Fprintln(env.Stdout, "With watch -tray, devstack and build proxy notices from the hub now also show as tray notifications. It runs nothing and moves no content.")
		}
		_ = policy.Audit(env.Config.Policy, "config.watch.notify", progress.OnOff(env.Config.Watch.Notify))
	}
	if h := env.Config.Hub; (key == "hub.tunnel_host" || key == "hub.tunnel_command") && !h.Tunneled() && h.TunnelHost+h.TunnelCommand != "" {
		other := "hub.tunnel_command"
		if h.TunnelHost == "" {
			other = "hub.tunnel_host"
		}
		fmt.Fprintf(env.Stdout, "The tunnel is used once %s is set too.\n", other)
	}
	if key == "hub.key_file" {
		if _, err := os.Stat(value); err != nil {
			fmt.Fprintf(env.Stdout, "Warning: %s does not exist yet.\n", value)
		}
	}
	if s.ssh && env.Config.Role == config.RoleEdge && env.Config.Hub.Host != "" && env.Config.Hub.User != "" {
		if err := syncSSHConfig(env.Config); err != nil {
			return fmt.Errorf("the configuration was saved, but ~/.ssh/config could not be updated: %w", err)
		}
		fmt.Fprintln(env.Stdout, "Updated the ~/.ssh/config block git uses.")
	}
	return nil
}

// syncSSHConfig regenerates the hub block in ~/.ssh/config from the configuration (only gitsi's block is replaced).
func syncSSHConfig(cfg *config.Config) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	return writeSSHConfig(filepath.Join(home, ".ssh"), cfg)
}

// writeSSHConfig is the ONLY place that writes ~/.ssh/config (git uses it to reach the hub): it replaces only gitsi's block and
// does it atomically, so a power loss or two gitsi processes at once never leave the file half written.
func writeSSHConfig(sshDir string, cfg *config.Config) error {
	file := filepath.Join(sshDir, "config")
	var existing []string
	b, err := readOwn(file)
	switch {
	case err == nil:
		existing = strings.Split(strings.ReplaceAll(string(b), "\r\n", "\n"), "\n")
	case !errors.Is(err, fs.ErrNotExist):
		return fmt.Errorf("read %s, which gitsi does not rewrite without reading it: %w", file, err)
	}
	alias := cfg.Hub.HostAlias()
	block := HostBlock(alias, cfg.Hub.Host, cfg.Hub.User, cfg.Hub.Port, cfg.Hub.KeyFile)
	if throughTunnel(cfg.Hub) { // the way that worked last: git follows gitsi
		block = tunnelBlock(block, cfg.Hub)
	}
	return writeOwnOnly(file, []byte(strings.Join(MergeSSHConfig(existing, alias, block), "\n")+"\n"))
}

// readOwn reads a file of the user's that gitsi rewrites, waiting out a transient sharing violation. A variable for tests.
var readOwn = fsx.ReadFileRetry

// writeOwnOnly writes a file of ~/.ssh that only this user may read. On Windows a new file takes the folder's permissions, and ssh
// refuses it when they let in anyone else, even an account that no longer exists.
func writeOwnOnly(file string, data []byte) error {
	if err := fsx.WriteFileAtomic(file, data, 0o600); err != nil || runtime.GOOS != "windows" {
		return err
	}
	me, err := user.Current()
	if err != nil {
		return err
	}
	out, err := procx.Background(exec.Command("icacls", file, "/inheritance:r", "/grant:r", "*"+me.Uid+":F", "*S-1-5-18:F", "*S-1-5-32-544:F")).CombinedOutput()
	if err != nil {
		return fmt.Errorf("permissions of %s: %w: %s", file, err, strings.TrimSpace(string(out)))
	}
	return nil
}

func orOff(s string) string {
	if s == "" {
		return "off"
	}
	return s
}

func setOnOff(dst *bool, v string) error {
	switch v {
	case "on":
		*dst = true
	case "off":
		*dst = false
	default:
		return fmt.Errorf("the value must be on or off: %q", v)
	}
	return nil
}

// completeConfig proposes the actions of 'gitsi config', the keys for get/set and on/off for the keys that accept it.
func completeConfig(_ context.Context, env *module.Env, args []string) []string {
	switch {
	case len(args) == 0:
		return []string{"show", "get", "set", "path"}
	case len(args) == 1 && (args[0] == "get" || args[0] == "set"):
		var keys []string
		for _, s := range settings() {
			if !s.hubOnly || env.Config.Role == config.RoleHub {
				keys = append(keys, s.name)
			}
		}
		return keys
	case len(args) == 2 && args[0] == "set":
		if s, ok := findSetting(args[1]); ok && (s.get(env.Config) == "on" || s.get(env.Config) == "off") {
			return []string{"on", "off"}
		}
	}
	return nil
}
