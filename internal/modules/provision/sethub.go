package provision

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/ident"
	"github.com/ShizukaJiku/gitsi/internal/install"
	"github.com/ShizukaJiku/gitsi/internal/layout"
	"github.com/ShizukaJiku/gitsi/internal/module"
	"github.com/ShizukaJiku/gitsi/internal/progress"
	"github.com/ShizukaJiku/gitsi/internal/safe"
	"github.com/ShizukaJiku/gitsi/internal/winps"
)

var (
	pubKeyRe       = regexp.MustCompile(`^(ssh-ed25519|ssh-rsa|ecdsa-sha2-\S+)\s+\S+`)
	privateRe      = regexp.MustCompile(`PRIVATE KEY`)
	publishHubSelf = install.PublishSelf
)

// HubOptions are setup hub's data.
type HubOptions struct {
	EdgeIP      string // edge IPs (or CIDRs), separated by commas: the firewall admits them besides the ones it already did
	PublicKey   string // the edge's public key
	User        string // hub user allowed to log in
	Port        int
	UserProfile string // User's profile folder (where ~/.ssh goes if not an administrator); empty: C:\Users\<User>
	ProgramData string // C:\ProgramData
	SSHDBinary  string // path of sshd.exe
}

// addresses splits EdgeIP, each address in its short form, the one Windows lists.
func (o HubOptions) addresses() []string {
	var list []string
	for _, a := range strings.Split(o.EdgeIP, ",") {
		a = strings.TrimSpace(a)
		if ip, err := netip.ParseAddr(a); err == nil {
			a = ip.String()
		} else if p, err := netip.ParsePrefix(a); err == nil {
			a = p.String()
		}
		list = append(list, a)
	}
	return list
}

// Validate checks the inputs, which end up inside PowerShell scripts.
func (o HubOptions) Validate() error {
	for _, a := range o.addresses() {
		if !validEdgeAddr(a) {
			return fmt.Errorf("-edge-ip must be an IP or a CIDR range (e.g. 192.168.1.7 or 192.168.1.0/24), or several separated by commas: %q", a)
		}
	}
	k := strings.TrimSpace(o.PublicKey)
	if privateRe.MatchString(k) {
		return errors.New("that looks like a PRIVATE key. Pass only the public key (.pub); never share the private one")
	}
	if !pubKeyRe.MatchString(k) || strings.ContainsAny(k, "\r\n'\"`$") {
		return errors.New("invalid public key (it must be a single line 'ssh-ed25519 AAAA... comment')")
	}
	if err := safe.Name("user", o.User); err != nil {
		return err
	}
	if o.Port < 1 || o.Port > 65535 {
		return fmt.Errorf("invalid port: %d", o.Port)
	}
	return nil
}

// validEdgeAddr accepts a real IP or CIDR range (not just IP-shaped): a 999.1.1.1 would reach the firewall step after
// sshd_config was already changed and sshd stopped. An IPv4 written as an IPv6 would admit nobody.
func validEdgeAddr(s string) bool {
	ip := net.ParseIP(s)
	if strings.Contains(s, "/") {
		ip, _, _ = net.ParseCIDR(s)
	}
	return ip != nil && (ip.To4() == nil || !strings.Contains(s, ":"))
}

// SetupHub provisions this machine as the hub, step by step. It is idempotent.
func SetupHub(ctx context.Context, sys System, o HubOptions) error {
	if err := o.Validate(); err != nil {
		return err
	}
	cfgPath := filepath.Join(o.ProgramData, "ssh", "sshd_config")
	bakPath := cfgPath + ".gitsi.bak"

	// Before touching anything: without knowing who is already admitted, writing the rule would lock the other edges out.
	admitted, err := admittedAddresses(ctx, sys)
	if err != nil {
		return err
	}

	// 1. OpenSSH Server. A hub that already works keeps sshd running: stopping it would cut every session the other edges hold
	// (watch, tunnels, agent sessions), and admitting one more edge changes nothing sshd reads at start. A fresh one is started
	// once, so that it creates sshd_config and its host keys, and stopped until it is hardened: the stock configuration takes
	// passwords. Until then it does not start with Windows either, or a restart after a failure would open it.
	sys.Logf("Installing/verifying OpenSSH Server...")
	state, err := sys.PowerShell(ctx, `$ErrorActionPreference = 'Stop'
if (-not (Get-Service sshd -ErrorAction SilentlyContinue)) {
  $cap = Get-WindowsCapability -Online -Name 'OpenSSH.Server*' | Select-Object -First 1
  Add-WindowsCapability -Online -Name $cap.Name | Out-Null
}
if ((Get-Service sshd).Status -eq 'Running') { 'running' } else {
  Set-Service -Name sshd -StartupType Manual
  # what keeps it from starting, such as a port in use or a broken configuration, may be what this run changes
  try { Start-Service sshd } catch { if (-not (Test-Path "$env:ProgramData\ssh\sshd_config")) { throw } }
  Stop-Service sshd
  'stopped'
}`)
	if err != nil {
		return fmt.Errorf("installing OpenSSH Server: %w", err)
	}
	lines := strings.Fields(state) // the answer is the last word: a warning may come before it
	running := len(lines) > 0 && lines[len(lines)-1] == "running"

	// 2. hardened sshd_config (with a backup of the original)
	sys.Logf("Hardening sshd_config (key only, only %s, local forwarding only)...", o.User)
	orig, err := sys.ReadFile(cfgPath)
	if err != nil {
		return fmt.Errorf("could not read %s: %w", cfgPath, err)
	}
	// keep the original; without gitsi's block the current file is the original, whatever an older install left there
	if _, err := sys.ReadFile(bakPath); errors.Is(err, fs.ErrNotExist) || err == nil && !strings.Contains(string(orig), "# --- gitsi (") {
		if err := sys.WriteFile(bakPath, orig); err != nil {
			return err
		}
	} else if err != nil {
		return fmt.Errorf("could not verify OpenSSH configuration backup %s: %w", bakPath, err)
	}
	hardened := []byte(strings.Join(HardenSSHD(strings.Split(strings.ReplaceAll(string(orig), "\r\n", "\n"), "\n"), o.User, o.Port), "\n") + "\n")
	// Line ends and trailing blank lines do not count: sshd reads the same, and they would make every run look like a change.
	norm := func(b []byte) string { return strings.TrimRight(strings.ReplaceAll(string(b), "\r\n", "\n"), "\n") }
	changed := norm(hardened) != norm(orig)
	if changed {
		if err := sys.WriteFile(cfgPath, hardened); err != nil {
			return err
		}
	}
	// restore puts back, after a failure, the configuration there was when THIS run started (the one that worked), not the
	// factory backup: on a second run the backup is the original, unhardened sshd_config.
	restore := func(cause error) error {
		if !changed {
			return cause
		}
		if err := sys.WriteFile(cfgPath, orig); err != nil {
			return errors.Join(cause, fmt.Errorf("restore previous sshd_config: %w", err))
		}
		return cause
	}

	// 3. PowerShell as SSH's default shell (with cmd.exe Git fails on the single quotes)
	sys.Logf("Setting PowerShell as SSH's default shell...")
	if _, err := sys.PowerShell(ctx, `$ErrorActionPreference = 'Stop'
if (-not (Test-Path 'HKLM:\SOFTWARE\OpenSSH')) { New-Item -Path 'HKLM:\SOFTWARE\OpenSSH' -Force | Out-Null } # -Force empties one that exists
New-ItemProperty -Path 'HKLM:\SOFTWARE\OpenSSH' -Name DefaultShell -Value "$env:SystemRoot\System32\WindowsPowerShell\v1.0\powershell.exe" -PropertyType String -Force | Out-Null`); err != nil {
		return restore(err)
	}

	// 4. Public key
	sys.Logf("Registering the edge's public key...")
	akPath, isAdmin, err := authorizedKeysFile(ctx, sys, o)
	if err != nil {
		return restore(err)
	}
	var existing []string
	if b, err := sys.ReadFile(akPath); err == nil {
		existing = strings.Split(strings.ReplaceAll(string(b), "\r\n", "\n"), "\n")
	} else if !errors.Is(err, fs.ErrNotExist) {
		return restore(fmt.Errorf("could not read existing authorized keys %s: %w", akPath, err))
	}
	keys, added := AddKeyLine(existing, o.PublicKey)
	if added || existing == nil {
		if err := sys.WriteFile(akPath, []byte(strings.Join(keys, "\n")+"\n")); err != nil {
			return restore(err)
		}
	}
	if err := restrictKeys(ctx, sys, akPath, o.User, isAdmin); err != nil {
		return restore(err)
	}
	sys.Logf("  administrator user: %v  file: %s  new key: %v", isAdmin, akPath, added)

	// 5. Firewall: only the edges can reach the SSH port; the ones already admitted stay
	prevPort := 0 // the port of the rule there was, for when sshd does not start on the new one
	if running && changed {
		if out, err := sys.PowerShell(ctx, winps.SSHRulePort); err == nil {
			prevPort, _ = strconv.Atoi(strings.TrimSpace(out))
		}
	}
	admitted = union(admitted, o.addresses()...)
	sys.Logf("Firewall: port %d only from %s...", o.Port, strings.Join(admitted, ", "))
	restorePort := func() error {
		if prevPort == 0 {
			return nil
		}
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute) // also after Ctrl+C
		defer cancel()
		if _, err := sys.PowerShell(ctx, admitScript(prevPort, admitted)); err != nil {
			return fmt.Errorf("the firewall does not admit the edges on port %d again: %w", prevPort, err)
		}
		return nil
	}
	if _, err := sys.PowerShell(ctx, admitScript(o.Port, admitted)); err != nil {
		return errors.Join(restore(err), restorePort()) // it may have changed the port before failing
	}

	// 6. Validate and (re)start, only what needs it: a new key and the firewall take effect without a restart.
	if running && !changed {
		sys.Logf("sshd keeps running: its configuration did not change.")
		return startWithWindows(ctx, sys)
	}
	sys.Logf("Validating and starting sshd...")
	if _, err := sys.Run(ctx, o.SSHDBinary, "-t"); err != nil {
		what := "sshd stays stopped until you fix it"
		if running {
			what = "sshd keeps running with it"
		}
		if changed {
			if rerr := sys.WriteFile(cfgPath, orig); rerr != nil {
				return errors.Join(fmt.Errorf("invalid sshd_config: %w", err), fmt.Errorf("restore previous sshd_config: %w", rerr))
			}
		}
		return errors.Join(fmt.Errorf("invalid sshd_config, the previous configuration was restored (%s): %w", what, err), restorePort())
	}
	start := `Start-Service sshd`
	if running {
		start = `Restart-Service sshd`
	}
	if _, err = sys.PowerShell(ctx, start); err == nil {
		return startWithWindows(ctx, sys)
	}
	if !running { // a fresh hub stays stopped: its previous configuration takes passwords
		return err
	}
	// It worked before this run: sshd -t does not see, for instance, that another program has the new port.
	if rerr := sys.WriteFile(cfgPath, orig); rerr != nil {
		return errors.Join(fmt.Errorf("sshd did not start: %w", err), fmt.Errorf("restore previous sshd_config: %w", rerr))
	}
	back := restorePort()
	again, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
	defer cancel()
	// Restart and not Start: a restart cut short may have left it running with the configuration just undone.
	if _, serr := sys.PowerShell(again, `Restart-Service sshd -Force`); serr != nil || back != nil {
		return errors.Join(fmt.Errorf("sshd did not start: %w", err), fmt.Errorf("its previous configuration was restored, but no edge may be able to log in: %w", errors.Join(serr, back)))
	}
	return fmt.Errorf("sshd did not start with the new configuration; the previous one was restored and it is running again: %w", err)
}

func startWithWindows(ctx context.Context, sys System) error {
	if _, err := sys.PowerShell(ctx, `Set-Service -Name sshd -StartupType Automatic`); err != nil {
		return fmt.Errorf("sshd is running, but it will not start with Windows: %w", err)
	}
	return nil
}

// ---- System implementations ----

// setupHubCmd is the `gitsi setup hub` command.
func setupHubCmd(ctx context.Context, env *module.Env, args []string) error {
	if len(args) > 0 && (args[0] == "ls" || args[0] == "rm") {
		return hubEdgesCmd(ctx, env, args)
	}
	return setupHubForOS(ctx, env, args, runtime.GOOS)
}

func setupUserHub(env *module.Env, home, repos string, dry bool) error {
	user, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	var lay layout.Layout
	configure := func(c *config.Config) error {
		if home != "" {
			c.Home = home
		}
		if repos != "" {
			c.ReposDir = repos
		}
		lay = layout.ForHub(c, user)
		if err := lay.Check(); err != nil {
			return err
		}
		if !filepath.IsAbs(lay.Home) || !filepath.IsAbs(lay.Repos) {
			return errors.New("hub folders must be absolute")
		}
		if dry {
			return nil
		}
		for _, dir := range []string{lay.Home, lay.Repos, lay.Mailbox, lay.Jobs} {
			if err := os.MkdirAll(dir, 0700); err != nil {
				return err
			}
		}
		self, err := os.Executable()
		if err != nil {
			return err
		}
		if _, err = install.PublishSelf(self, lay.Binary); err != nil {
			return err
		}
		c.Role = config.RoleHub
		return nil
	}
	if dry {
		preview := *env.Config
		err = configure(&preview)
	} else {
		err = env.Config.Update(configure)
	}
	if err != nil {
		return err
	}
	printLayout(env.Stdout, lay)
	fmt.Fprintln(env.Stdout, "Configure SSH, authorized keys and firewall separately.")
	if lay.Home != filepath.Join(user, ".gitsi") {
		fmt.Fprintln(env.Stdout, "For custom home, make this gitsi available on the SSH user's PATH.")
	}
	return nil
}

func sshdBinary() string {
	return filepath.Join(os.Getenv("SystemRoot"), "System32", "OpenSSH", "sshd.exe")
}

func setupHubForOS(ctx context.Context, env *module.Env, args []string, platform string) error {
	return setupHubForOSWith(ctx, env, args, platform, IsAdmin, nil)
}

// setupHubForOSWith supplies the two machine-specific decisions so the successful Windows completion path can be tested
// without elevating or changing the host.
func setupHubForOSWith(ctx context.Context, env *module.Env, args []string, platform string, isAdmin func() bool, machine System) error {
	fs := module.NewFlagSet("setup hub", env.Stderr)
	edgeIP := fs.String("edge-ip", "", "edge IP (or CIDR) to admit in the firewall; several, separated by commas. The ones already admitted stay")
	edge := fs.String("edge", "", "name for the edge in 'setup hub ls' (default: its IP)")
	host := fs.String("host", "", "this hub's address, as the edge knows it: on any other machine nothing is changed")
	pub := fs.String("public-key", "", "the edge's public key (line 'ssh-ed25519 ...')")
	pubFile := fs.String("public-key-file", "", ".pub file with the edge's public key")
	user := fs.String("user", os.Getenv("USERNAME"), "user of this machine allowed to log in over SSH")
	port := fs.Int("port", 22, "SSH port; when it is not given, the one gitsi already uses on this machine")
	homeDir := fs.String("home", "", "gitsi's root on this hub: binary, mailbox, jobs (default <home folder>/.gitsi)")
	reposDir := fs.String("repos-dir", "", "folder of the bridge repos (default <home>/repos)")
	dry := fs.Bool("dry-run", false, "show what it would do without changing anything")
	reserve := fs.Bool("reserve", false, "on an edge: prepare it to become the hub, and to be entered from the other machines, without changing hubs")
	tunnel := fs.String("tunnel", "", "with -reserve: the host of a tunnel to this machine, for the edges on other networks")
	off := fs.Bool("off", false, "with -reserve: undo it. The SSH server closes and the hub stops copying here")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return errors.New("unexpected setup hub arguments")
	}
	if *off && !*reserve {
		return errors.New("-off goes with -reserve")
	}
	if *tunnel != "" && !*reserve {
		return errors.New("-tunnel goes with -reserve")
	}
	if platform != "windows" {
		var unsupported []string
		fs.Visit(func(f *flag.Flag) {
			switch f.Name {
			case "home", "repos-dir", "dry-run":
			default:
				unsupported = append(unsupported, "-"+f.Name)
			}
		})
		if len(unsupported) > 0 {
			return fmt.Errorf("configure SSH separately on %s, unsupported flags: %s", platform, strings.Join(unsupported, ", "))
		}
		return setupUserHub(env, *homeDir, *reposDir, *dry)
	}
	if *reserve {
		takes := []string{"reserve", "tunnel", "host", "user", "port", "dry-run"}
		if *off {
			takes = []string{"reserve", "off", "dry-run"}
		}
		var wrong []string
		fs.Visit(func(f *flag.Flag) {
			if !slices.Contains(takes, f.Name) {
				wrong = append(wrong, "-"+f.Name)
			}
		})
		if len(wrong) > 0 && *off {
			return fmt.Errorf("%s does not go with -reserve -off", strings.Join(wrong, ", "))
		}
		if len(wrong) > 0 {
			return fmt.Errorf("%s does not go with -reserve: the hub says which machines to admit", strings.Join(wrong, ", "))
		}
		if *off && !*dry && !isAdmin() {
			return errors.New("setup hub needs administrator rights: open PowerShell as Administrator (or use -dry-run to see the plan)")
		}
		if machine == nil {
			machine = realSystem{out: env.Stdout}
		}
		if *off {
			return endReserve(ctx, env, machine, *dry)
		}
		if *host == "" {
			*host = localIPToward(env.Config.Hub.Host, env.Config.Hub.Port)
		} else if !isThisMachine(ctx, *host) {
			return fmt.Errorf("%s is not an address of this machine. Nothing was changed", *host)
		}
		if !*dry && !isAdmin() {
			return errors.New("setup hub needs administrator rights: open PowerShell as Administrator (or use -dry-run to see the plan)")
		}
		opts := hubUserOptions(*user)
		given := false
		fs.Visit(func(f *flag.Flag) { given = given || f.Name == "port" })
		if saved := env.Config.Reserve.Port; !given && saved != 0 {
			*port = saved
		}
		opts.Port, opts.SSHDBinary = *port, sshdBinary()
		return setupReserve(ctx, env, machine, opts, *host, *tunnel, *dry)
	}
	if *pubFile != "" {
		b, err := os.ReadFile(*pubFile)
		if err != nil {
			return err
		}
		for _, l := range strings.Split(string(b), "\n") {
			if strings.TrimSpace(l) != "" {
				*pub = strings.TrimSpace(l)
				break
			}
		}
	}
	opts := hubUserOptions(*user)
	opts.EdgeIP, opts.PublicKey, opts.Port = *edgeIP, *pub, *port
	opts.SSHDBinary = sshdBinary()
	if *edgeIP == "" && *pub == "" {
		return fmt.Errorf("start on the edge, the machine you work on: gitsi setup edge -host <this machine's address> -user %s. It prints the whole command to run here", *user)
	}
	if err := opts.Validate(); err != nil {
		return fmt.Errorf("%w\nusage: gitsi setup hub -edge-ip <ip> -public-key \"ssh-ed25519 ...\" [-user <user>] [-dry-run]", err)
	}

	fingerprint, err := Fingerprint(opts.PublicKey)
	if err != nil {
		return err
	}
	if *edge != "" && !ident.Named(*edge) {
		return fmt.Errorf("invalid -edge: %q (letters, digits, dot, dash, underscore and @)", *edge)
	}
	if *host != "" && !isThisMachine(ctx, *host) {
		name, _ := os.Hostname()
		return fmt.Errorf("this command is for the machine at %s, and this one (%s) does not have that address: run it there. Nothing was changed", *host, name)
	}

	var sys System = realSystem{out: env.Stdout}
	if *dry {
		fmt.Fprintln(env.Stdout, "-dry-run mode: nothing is changed. (The key step assumes a non-administrator user.)")
		sys = dryRun{
			realSystem:  realSystem{out: env.Stdout},
			sshdConfig:  filepath.Join(opts.ProgramData, "ssh", "sshd_config"),
			sshdDefault: filepath.Join(filepath.Dir(opts.SSHDBinary), "sshd_config_default"),
		}
	} else if !isAdmin() {
		return errors.New("setup hub needs administrator rights: open PowerShell as Administrator (or use -dry-run to see the plan)")
	} else if machine != nil {
		sys = machine
	}

	me, asker := self(env), sys
	if *dry {
		asker = realSystem{out: env.Stdout}
	}
	profile, err := actAs(ctx, env, asker, opts.User)
	if err != nil && !*dry {
		return fmt.Errorf("%w. Nothing was changed", err)
	}
	if profile != "" {
		opts.UserProfile = profile
	}
	if err := checkEdge(env.Config, *edge, fingerprint); err != nil {
		return err
	}

	// Admitting one more edge does not move sshd from where the others look for it, also on a reserve or a former hub.
	if b, err := sys.ReadFile(filepath.Join(opts.ProgramData, "ssh", "sshd_config")); err == nil {
		usedPort, usedUser := managedLogin(string(b))
		given := false
		fs.Visit(func(f *flag.Flag) { given = given || f.Name == "port" })
		if usedPort != 0 && !given {
			opts.Port = usedPort
		}
		others := false
		if usedPort != 0 && opts.Port != usedPort || usedUser != "" && !strings.EqualFold(usedUser, opts.User) {
			if others, err = admitsOthers(ctx, env, sys, usedUser, fingerprint, *dry); err != nil {
				return err
			}
		}
		if usedPort != 0 && opts.Port != usedPort && others {
			return fmt.Errorf("the machines admitted here enter on port %d, and -port %d would lock them out. Admit this one with -port %d, here and in its setup edge, or remove the others first (gitsi setup hub ls, and rm). Nothing was changed", usedPort, opts.Port, usedPort)
		}
		if usedUser != "" && !strings.EqualFold(usedUser, opts.User) && others {
			return fmt.Errorf("the machines admitted here log in as %s, and -user %s would lock them out. Admit this one with -user %s, or remove the others first (gitsi setup hub ls, and rm). Nothing was changed", usedUser, opts.User, usedUser)
		}
	}

	folders := func(c *config.Config) {
		if *homeDir != "" {
			c.Home = *homeDir
		}
		if *reposDir != "" {
			c.ReposDir = *reposDir
		}
	}
	userHome, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	preview := *env.Config
	folders(&preview)
	lay := layout.ForHub(&preview, userHome)
	if !absolute(lay.Home) || !absolute(lay.Repos) {
		return fmt.Errorf("the folders of this hub (%s and %s) must be absolute paths: give -home and -repos-dir. Nothing was changed", lay.Home, lay.Repos)
	}
	if err := lay.Check(); err != nil {
		return fmt.Errorf("%w. Nothing was changed", err)
	}

	if err := SetupHub(ctx, sys, opts); err != nil {
		return err
	}
	if *dry {
		return nil
	}

	// Hub role and layout: THIS machine decides it (defaults unless given) and announces it to the edges.
	err = env.Config.Update(func(c *config.Config) error {
		folders(c)
		c.Role = config.RoleHub
		recordEdge(c, *edge, fingerprint, opts.addresses())
		return EnsureHubDirs(layout.ForHub(c, userHome)) // the folders before the role that announces them
	})
	if err != nil {
		return err
	}
	lay = layout.ForHub(env.Config, userHome)
	if profile != "" { // whoever runs this works on the same hub, until they pair this machine with another
		err := adopt(env, me, func(c *config.Config) { c.Role, c.Home, c.ReposDir = config.RoleHub, lay.Home, lay.Repos })
		if err != nil {
			return err
		}
	}
	// The hub publishes itself in its Home: without this step the edge could neither start `serve` nor download updates.
	published := ""
	if self, serr := os.Executable(); serr == nil {
		if sum, perr := publishHubSelf(self, filepath.FromSlash(lay.Binary)); perr == nil {
			published = sum
		} else {
			fmt.Fprintf(env.Stdout, "Warning: could not publish gitsi in %s: %v (run 'gitsi update -publish')\n", lay.Binary, perr)
		}
	}

	ips := hubAddresses(ctx, sys, opts.addresses()[0])
	admitted, aerr := admittedAddresses(ctx, sys)
	if aerr != nil || len(admitted) == 0 {
		admitted = opts.addresses()
	}
	fmt.Fprintf(env.Stdout, "\nDone. This machine is now a hub.\n  Allowed user: %s\n  Port: %d (only from %s)\n  This machine's IP(s): %s\n",
		opts.User, opts.Port, strings.Join(admitted, ", "), strings.Join(ips, ", "))
	fmt.Fprintln(env.Stdout, "Layout (decided by this hub and announced to the edges):")
	printLayout(env.Stdout, lay)
	if published != "" {
		fmt.Fprintln(env.Stdout, "  gitsi published in that folder (SHA256 "+progress.ShortDigest(published)+"): the edges can now connect and update")
	}
	if _, err := exec.LookPath("gitsi"); err != nil {
		fmt.Fprintf(env.Stdout, "Warning: gitsi is not on this account's PATH, so a new terminal will not find it. Add this folder to it: %s\n", filepath.Dir(filepath.FromSlash(lay.Binary)))
	}
	fmt.Fprintln(env.Stdout, "Recommended: pin this IP in the router (DHCP reservation) so it does not change.")

	// Pairing ends on the edge: the exact command is printed, with the hub's fingerprint for it to verify and pin.
	warnOpenRules(ctx, env, sys)
	hubIP := *host
	if hubIP == "" {
		hubIP = pickIP(ips, opts.addresses()[0])
	}
	fp, _ := hubHostFingerprint(sys, opts.ProgramData) // when it cannot be read, the command is printed without a fingerprint
	fmt.Fprint(env.Stdout, pairingGuidance(fp, hubIP, opts.User, opts.Port))
	return nil
}

// absolute says whether p, in the slash form of a layout, is absolute on the hub, which runs Windows.
func absolute(p string) bool {
	return filepath.IsAbs(filepath.FromSlash(p)) || len(p) > 2 && p[1:3] == ":/"
}

// admitsOthers says whether a key other than the one of fingerprint logs in here as user, registered by gitsi or not. A dry run,
// which does not ask Windows where the keys are, and an unknown user leave only the registered ones.
func admitsOthers(ctx context.Context, env *module.Env, sys System, user, fingerprint string, dry bool) (bool, error) {
	if slices.ContainsFunc(env.Config.Edges, func(e config.Edge) bool { return e.Key != fingerprint }) {
		return true, nil
	}
	if dry || user == "" {
		return false, nil
	}
	opts := hubUserOptions(user)
	if profile, err := profileOf(ctx, sys, user); opts.UserProfile == "" && err == nil {
		opts.UserProfile = profile
	}
	file, _, err := authorizedKeysFile(ctx, sys, opts)
	if err != nil {
		return false, err
	}
	b, err := sys.ReadFile(file)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return false, fmt.Errorf("could not read which keys log in here as %s, and this change could lock them out. Nothing was changed: %w", user, err)
	}
	return slices.ContainsFunc(hubEdges(nil, string(b), true), func(r edgeRow) bool { return r.Key != fingerprint }), nil
}

// profileOf is the profile folder of an account of this machine.
func profileOf(ctx context.Context, sys System, user string) (string, error) {
	out, err := sys.PowerShell(ctx, fmt.Sprintf(profileScript, user))
	profile := strings.TrimSpace(out)
	if err != nil || !absolute(filepath.ToSlash(profile)) {
		return "", fmt.Errorf("the account %s has no profile folder on this machine: check its name, or log in to Windows with it once and repeat (%v)", user, err)
	}
	return profile, nil
}

// identity is the account whose configuration and folders gitsi works on: the environment says which.
type identity struct {
	cfg        *config.Config
	home, user string
}

func self(env *module.Env) identity {
	home, _ := os.UserHomeDir()
	return identity{env.Config, home, os.Getenv("USERNAME")}
}

func (i identity) use(env *module.Env) error {
	err := errors.Join(os.Setenv("USERPROFILE", i.home), os.Setenv("USERNAME", i.user))
	if os.Getenv("HOME") != "" {
		err = errors.Join(err, os.Setenv("HOME", i.home))
	}
	env.Config = i.cfg
	return err
}

// actAs makes the rest of this command work on the configuration and folders of user, the account the edges log in as, when an
// administrator runs it from another one: that is where gitsi looks for them in an edge's session. It returns that account's profile, ""
// when it is the one running this. The edges that the administrator's own configuration has (5.3 recorded them there) count as that
// account's: adopt saves it. What an administrator writes in the profile is user's too, by the folder's own permissions.
func actAs(ctx context.Context, env *module.Env, sys System, user string) (string, error) {
	me := self(env)
	if strings.EqualFold(user, me.user) {
		return "", nil
	}
	profile, err := profileOf(ctx, sys, user)
	if err != nil {
		return "", err
	}
	if err := (identity{nil, profile, user}).use(env); err != nil {
		return "", errors.Join(err, me.use(env))
	}
	cfg, err := config.Load()
	if err != nil {
		return "", errors.Join(fmt.Errorf("could not read the gitsi configuration of %s: %w", user, err), me.use(env))
	}
	env.Config = cfg
	addEdges(cfg, me.cfg.Edges)
	return profile, nil
}

func addEdges(c *config.Config, edges []config.Edge) {
	for _, e := range edges {
		if i := slices.IndexFunc(c.Edges, func(o config.Edge) bool { return o.Key == e.Key }); i >= 0 {
			c.Edges[i].Addresses = union(c.Edges[i].Addresses, e.Addresses...)
		} else {
			c.Edges = append(c.Edges, e)
		}
	}
}

// adopt moves the edges recorded in the configuration of from to the one in use now, which actAs loaded. also is what
// else changes in the first one.
func adopt(env *module.Env, from identity, also func(*config.Config)) error {
	edges := from.cfg.Edges
	if len(edges) == 0 && also == nil {
		return nil
	}
	if err := env.Config.Update(func(c *config.Config) error { addEdges(c, edges); return nil }); err != nil {
		return err
	}
	now := self(env)
	if err := from.use(env); err != nil {
		return errors.Join(err, now.use(env))
	}
	return errors.Join(from.cfg.Update(func(c *config.Config) error {
		c.Edges = nil
		if also != nil {
			also(c)
		}
		return nil
	}), now.use(env))
}

const profileScript = `$ErrorActionPreference = 'Stop'
$sid = ([Security.Principal.NTAccount]'%s').Translate([Security.Principal.SecurityIdentifier]).Value
(Get-ItemProperty -LiteralPath "HKLM:\SOFTWARE\Microsoft\Windows NT\CurrentVersion\ProfileList\$sid").ProfileImagePath`
