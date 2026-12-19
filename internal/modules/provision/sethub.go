package provision

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"

	"io"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/fsx"
	"github.com/ShizukaJiku/gitsi/internal/install"
	"github.com/ShizukaJiku/gitsi/internal/layout"
	"github.com/ShizukaJiku/gitsi/internal/module"
	"github.com/ShizukaJiku/gitsi/internal/procx"
	"github.com/ShizukaJiku/gitsi/internal/progress"
	"github.com/ShizukaJiku/gitsi/internal/safe"
	"github.com/ShizukaJiku/gitsi/internal/winps"
)

var (
	pubKeyRe       = regexp.MustCompile(`^(ssh-ed25519|ssh-rsa|ecdsa-sha2-\S+)\s+\S+`)
	privateRe      = regexp.MustCompile(`PRIVATE KEY`)
	publishHubSelf = install.PublishSelf
)

// System abstracts what setup hub does to the machine, to test it and to offer -dry-run.
type System interface {
	PowerShell(ctx context.Context, script string) (string, error)
	Run(ctx context.Context, name string, args ...string) (string, error)
	ReadFile(path string) ([]byte, error)
	WriteFile(path string, data []byte) error
	Logf(format string, a ...any)
}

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

// addresses splits EdgeIP.
func (o HubOptions) addresses() []string {
	var list []string
	for _, a := range strings.Split(o.EdgeIP, ",") {
		list = append(list, strings.TrimSpace(a))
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

// validEdgeAddr accepts a real IPv4 or IPv4 CIDR range (not just IP-shaped): a 999.1.1.1 would reach the firewall step after
// sshd_config was already changed and sshd stopped.
func validEdgeAddr(s string) bool {
	if strings.Contains(s, "/") {
		ip, _, err := net.ParseCIDR(s)
		return err == nil && ip.To4() != nil && !strings.Contains(s, ":")
	}
	ip := net.ParseIP(s)
	return ip != nil && ip.To4() != nil && !strings.Contains(s, ":")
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
	// passwords.
	sys.Logf("Installing/verifying OpenSSH Server...")
	state, err := sys.PowerShell(ctx, `$cap = Get-WindowsCapability -Online -Name 'OpenSSH.Server*' | Select-Object -First 1
if ($cap.State -ne 'Installed') { Add-WindowsCapability -Online -Name $cap.Name | Out-Null }
Set-Service -Name sshd -StartupType Automatic
if ((Get-Service sshd).Status -eq 'Running') { 'running' } else { Start-Service sshd; Stop-Service sshd; 'stopped' }`)
	if err != nil {
		return fmt.Errorf("installing OpenSSH Server: %w", err)
	}
	running := strings.TrimSpace(state) == "running"

	// 2. hardened sshd_config (with a backup of the original)
	sys.Logf("Hardening sshd_config (key only, only %s, local forwarding only)...", o.User)
	orig, err := sys.ReadFile(cfgPath)
	if err != nil {
		return fmt.Errorf("could not read %s: %w", cfgPath, err)
	}
	if _, err := sys.ReadFile(bakPath); errors.Is(err, fs.ErrNotExist) { // keep the original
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
	if _, err := sys.PowerShell(ctx, `New-Item -Path 'HKLM:\SOFTWARE\OpenSSH' -Force | Out-Null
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
	lines, added := AddKeyLine(existing, o.PublicKey)
	if added || existing == nil {
		if err := sys.WriteFile(akPath, []byte(strings.Join(lines, "\n")+"\n")); err != nil {
			return restore(err)
		}
	}
	grant := []string{akPath, "/inheritance:r", "/grant", "SYSTEM:F"}
	if isAdmin {
		grant = append(grant, "/grant", "*S-1-5-32-544:F")
	} else {
		grant = append(grant, "/grant", o.User+":F")
	}
	if _, err := sys.Run(ctx, "icacls", grant...); err != nil {
		return restore(fmt.Errorf("permissions of %s: %w", akPath, err))
	}
	sys.Logf("  administrator user: %v  file: %s  new key: %v", isAdmin, akPath, added)

	// 5. Firewall: only the edges can reach the SSH port; the ones already admitted stay
	admitted = union(admitted, o.addresses()...)
	sys.Logf("Firewall: port %d only from %s...", o.Port, strings.Join(admitted, ", "))
	if _, err := sys.PowerShell(ctx, admitScript(o.Port, admitted)); err != nil {
		return restore(err)
	}

	// 6. Validate and (re)start, only what needs it: a new key and the firewall take effect without a restart.
	if running && !changed {
		sys.Logf("sshd keeps running: its configuration did not change.")
		return nil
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
		return fmt.Errorf("invalid sshd_config, the previous configuration was restored (%s): %w", what, err)
	}
	start := `Start-Service sshd`
	if running {
		start = `Restart-Service sshd`
	}
	if _, err := sys.PowerShell(ctx, start); err != nil {
		return err
	}
	return nil
}

// ---- System implementations ----

type realSystem struct{ out io.Writer }

func (s realSystem) PowerShell(ctx context.Context, script string) (string, error) {
	return s.Run(ctx, "powershell.exe", "-NoProfile", "-NonInteractive", "-Command", script)
}

func (s realSystem) Run(ctx context.Context, name string, args ...string) (string, error) {
	var buf bytes.Buffer
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = winps.Env(os.Environ()) // setup hub runs powershell.exe, often from a PowerShell 7 console
	cmd.Stdout, cmd.Stderr = &buf, &buf
	err := procx.Background(cmd).Run()
	if err != nil {
		return buf.String(), fmt.Errorf("%s: %w: %s", name, err, strings.TrimSpace(buf.String()))
	}
	return buf.String(), nil
}

func (s realSystem) ReadFile(p string) ([]byte, error) { return os.ReadFile(p) }
func (s realSystem) WriteFile(p string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	return fsx.WriteFileAtomic(p, data, 0o644) // whole or not at all: sshd must never read half a configuration or key list
}
func (s realSystem) Logf(f string, a ...any) { fmt.Fprintf(s.out, f+"\n", a...) }

// dryRun reads real files but neither writes nor runs anything: it only shows what it would do.
type dryRun struct {
	realSystem
	sshdConfig  string // sshd_config: when it does not exist yet (OpenSSH Server not installed), it reads instead...
	sshdDefault string // ...sshd_config_default, the one OpenSSH copies when sshd starts for the first time
}

// defaultSSHDConfig is the effective content of Win32-OpenSSH's sshd_config_default, for when not even that file exists yet.
const defaultSSHDConfig = `AuthorizedKeysFile	.ssh/authorized_keys
Subsystem	sftp	sftp-server.exe
Match Group administrators
       AuthorizedKeysFile __PROGRAMDATA__/ssh/administrators_authorized_keys
`

// ReadFile: in real mode step 1 installs OpenSSH Server and starts sshd, which creates sshd_config. In -dry-run that step does not
// run, so on a machine without OpenSSH Server the file does not exist: the plan is computed on the one that would be created.
func (d dryRun) ReadFile(p string) ([]byte, error) {
	b, err := d.realSystem.ReadFile(p)
	if err == nil || d.sshdConfig == "" || p != d.sshdConfig || !errors.Is(err, fs.ErrNotExist) {
		return b, err
	}
	if b, derr := d.realSystem.ReadFile(d.sshdDefault); derr == nil {
		fmt.Fprintf(d.out, "  [dry-run] %s does not exist yet (OpenSSH Server not installed): the plan starts from %s\n", p, d.sshdDefault)
		return b, nil
	}
	fmt.Fprintf(d.out, "  [dry-run] %s does not exist yet (OpenSSH Server not installed): the plan starts from OpenSSH's factory configuration\n", p)
	return []byte(defaultSSHDConfig), nil
}

func (d dryRun) PowerShell(ctx context.Context, script string) (string, error) {
	if script == winps.SSHRuleAddresses { // it only reads, and the plan must show the edges that stay
		out, err := d.realSystem.PowerShell(ctx, script)
		if err != nil {
			fmt.Fprintln(d.out, "  [dry-run] could not read which machines the firewall already admits; the real run needs it")
		}
		return out, nil
	}
	fmt.Fprintf(d.out, "  [dry-run] PowerShell:\n    %s\n", strings.ReplaceAll(script, "\n", "\n    "))
	return "", nil
}
func (d dryRun) Run(_ context.Context, name string, args ...string) (string, error) {
	fmt.Fprintf(d.out, "  [dry-run] run: %s %s\n", name, strings.Join(args, " "))
	return "", nil
}
func (d dryRun) WriteFile(p string, data []byte) error {
	fmt.Fprintf(d.out, "  [dry-run] write %s (%d bytes)\n", p, len(data))
	return nil
}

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
	port := fs.Int("port", 22, "SSH port")
	homeDir := fs.String("home", "", "gitsi's root on this hub: binary, mailbox, jobs (default <home folder>/.gitsi)")
	reposDir := fs.String("repos-dir", "", "folder of the bridge repos (default <home>/repos)")
	dry := fs.Bool("dry-run", false, "show what it would do without changing anything")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return errors.New("unexpected setup hub arguments")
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
	opts.SSHDBinary = filepath.Join(os.Getenv("SystemRoot"), "System32", "OpenSSH", "sshd.exe")
	if err := opts.Validate(); err != nil {
		return fmt.Errorf("%w\nusage: gitsi setup hub -edge-ip <ip> -public-key \"ssh-ed25519 ...\" [-user <user>] [-dry-run]", err)
	}

	fingerprint, err := Fingerprint(opts.PublicKey)
	if err != nil {
		return err
	}
	if *edge != "" && !edgeNameRe.MatchString(*edge) {
		return fmt.Errorf("invalid -edge: %q (letters, digits, dot, dash, underscore and @)", *edge)
	}
	if err := checkEdge(env.Config, *edge, fingerprint); err != nil {
		return err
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

	if err := SetupHub(ctx, sys, opts); err != nil {
		return err
	}
	if *dry {
		return nil
	}

	// Hub role and layout: THIS machine decides it (defaults unless given) and announces it to the edges.
	userHome, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	err = env.Config.Update(func(c *config.Config) error {
		if *homeDir != "" {
			c.Home = *homeDir
		}
		if *reposDir != "" {
			c.ReposDir = *reposDir
		}
		c.Role = config.RoleHub
		recordEdge(c, *edge, fingerprint, opts.addresses())
		return EnsureHubDirs(layout.ForHub(c, userHome)) // the folders before the role that announces them
	})
	if err != nil {
		return err
	}
	lay := layout.ForHub(env.Config, userHome)
	// The hub publishes itself in its Home: without this step the edge could neither start `serve` nor download updates.
	published := ""
	if self, serr := os.Executable(); serr == nil {
		if sum, perr := publishHubSelf(self, filepath.FromSlash(lay.Binary)); perr == nil {
			published = sum
		} else {
			fmt.Fprintf(env.Stdout, "Warning: could not publish gitsi in %s: %v (run 'gitsi update -publish')\n", lay.Binary, perr)
		}
	}

	ips, _ := sys.PowerShell(ctx, `Get-NetIPAddress -AddressFamily IPv4 | Where-Object { $_.IPAddress -notmatch '^(127\.|169\.254\.)' } | ForEach-Object { $_.IPAddress }`)
	admitted, aerr := admittedAddresses(ctx, sys)
	if aerr != nil || len(admitted) == 0 {
		admitted = opts.addresses()
	}
	fmt.Fprintf(env.Stdout, "\nDone. This machine is now a hub.\n  Allowed user: %s\n  Port: %d (only from %s)\n  This machine's IP(s): %s\n",
		opts.User, opts.Port, strings.Join(admitted, ", "), strings.Join(strings.Fields(ips), ", "))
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
		hubIP = pickIP(strings.Fields(ips), opts.addresses()[0])
	}
	fp, _ := hubHostFingerprint(sys, opts.ProgramData) // when it cannot be read, the command is printed without a fingerprint
	fmt.Fprint(env.Stdout, pairingGuidance(fp, hubIP, opts.User))
	return nil
}
