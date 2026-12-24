package provision

import (
	"context"
	"crypto/rand"
	"errors"
	"flag"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/fault"
	"github.com/ShizukaJiku/gitsi/internal/hubssh"
	"github.com/ShizukaJiku/gitsi/internal/hubview"
	"github.com/ShizukaJiku/gitsi/internal/machines"
	"github.com/ShizukaJiku/gitsi/internal/module"
	"github.com/ShizukaJiku/gitsi/internal/progress"
	"github.com/ShizukaJiku/gitsi/internal/prompt"
	"github.com/ShizukaJiku/gitsi/internal/safe"
	"github.com/ShizukaJiku/gitsi/internal/transport"
	"github.com/ShizukaJiku/gitsi/internal/watch"
)

// initCmd sets this machine up as an edge: key, ~/.ssh/config, gitsi's config and a connection test.
func initCmd(ctx context.Context, env *module.Env, args []string) error {
	fs := module.NewFlagSet("setup edge", env.Stderr)
	host := fs.String("host", "", "hub IP or name")
	user := fs.String("user", "", "user on the hub")
	port := fs.Int("port", 0, "hub's SSH port (default 22)")
	key := fs.String("key", "", "private key (default ~/.ssh/gitsi_ed25519; created when missing)")
	alias := fs.String("alias", "gitsi-hub", "SSH alias git uses")
	hostKey := fs.String("hostkey", "", "the hub's SHA256 fingerprint (shown by 'gitsi setup hub'): verified and pinned in known_hosts")
	yes := fs.Bool("yes", false, "on a hub, do not ask before turning it into an edge")
	tunnelHost := fs.String("tunnel", "", "host of a tunnel to the hub, used when no address answers (with -tunnel-command)")
	tunnelCommand := fs.String("tunnel-command", "", "the command OpenSSH runs to reach the tunnel (ProxyCommand; %h is its host)")
	if err := fs.Parse(args); err != nil {
		return err
	}

	cfg := env.Config
	if *host == "" || *user == "" {
		return errors.New("usage: gitsi setup edge -host <hub-ip> -user <user-on-the-hub> [-hostkey SHA256:...]")
	}
	for _, c := range []error{safe.Host(*host), safe.Name("user", *user), safe.Name("alias", *alias)} {
		if c != nil {
			return c
		}
	}
	if saved := cfg.Hub; saved.Host == *host && saved.User == *user { // pairing again changes only what is given
		given := map[string]bool{}
		fs.Visit(func(f *flag.Flag) { given[f.Name] = true })
		if !given["port"] {
			*port = saved.Port
		}
		if !given["key"] {
			*key = saved.KeyFile
		}
	}
	if *port < 0 || *port > 65535 {
		return fmt.Errorf("invalid port: %d (0-65535; 0 = 22)", *port)
	}
	if _, err := keyPath(*key); err != nil { // now, before the hub's key is pinned
		return err
	}
	if (*tunnelHost == "") != (*tunnelCommand == "") {
		return errors.New("-tunnel and -tunnel-command go together: the tunnel's host and the command that reaches it")
	}
	tunneled := *tunnelHost != ""
	if tunneled {
		if err := safe.Host(*tunnelHost); err != nil {
			return fmt.Errorf("-tunnel: %w", err)
		}
		if err := config.ValidTunnelCommand(*tunnelCommand); err != nil {
			return fmt.Errorf("-tunnel-command: %w", err)
		}
	}

	if ip := net.ParseIP(*host); (ip == nil || !ip.IsLoopback()) && !strings.EqualFold(*host, "localhost") && isThisMachine(ctx, *host) {
		return fmt.Errorf("%s is this machine: run 'setup edge' on the machine that will use it as its hub. Nothing was changed", *host)
	}
	if cfg.Role == config.RoleHub && !*yes {
		if err := confirmNoLongerHub(env); err != nil {
			return err
		}
	}

	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	sshDir := filepath.Join(home, ".ssh")
	if err := os.MkdirAll(sshDir, 0o700); err != nil {
		return err
	}

	// 1. Hub fingerprint, before anything is written: with -hostkey a different or unreadable key stops here, so neither the key,
	// nor ~/.ssh/config (whose alias git uses with accept-new), nor the configuration point to a machine that failed the check.
	// Without -hostkey it is shown for the user to compare.
	// Away from the hub's network its address does not answer: the key is read through the tunnel instead, and only a key that
	// matches -hostkey is accepted, because anyone can stand behind a tunnel's name (D48).
	knownHosts := filepath.Join(sshDir, "known_hosts")
	pinned := knownFingerprint(knownHosts, cfg.Hub.Host, cfg.Hub.Port) // VerifyHostKey may replace it
	hk, herr := VerifyHostKey(ctx, hostScanner, *host, *port, *hostKey, knownHosts)
	via := ""
	if errors.Is(herr, ErrUnreadableKey) && tunneled {
		if *hostKey == "" {
			return fmt.Errorf("%s does not answer from this network, and through the tunnel the hub's key is verified with -hostkey: "+
				"add the fingerprint 'gitsi setup hub' showed (-hostkey SHA256:...), or pair on the hub's network. Nothing was changed", *host)
		}
		hk, herr = VerifyHostKey(ctx, tunnelScanner(*tunnelHost, *tunnelCommand, *user), *host, *port, *hostKey, knownHosts)
		via = " through the tunnel"
	}
	if via == "" && herr != nil && *hostKey != "" && tunneled { // another machine may have the hub's address on this network: the key decides
		if there, err := VerifyHostKey(ctx, tunnelScanner(*tunnelHost, *tunnelCommand, *user), *host, *port, *hostKey, knownHosts); err == nil {
			hk, herr, via = there, nil, " through the tunnel"
		}
	}
	switch {
	case via != "" && errors.Is(herr, ErrUnreadableKey):
		return &fault.Error{Kind: fault.Unreachable, Err: herr,
			Msg:  fmt.Sprintf("could not read the hub's key through the tunnel (%s)", *tunnelHost),
			Hint: "check that the tunnel's command works and its access has not expired, and that the hub and its tunnel are on; nothing was saved"}
	case herr != nil && *hostKey != "":
		return hostKeyFailure(herr, *host, *port)
	case hk.Pinned:
		fmt.Fprintf(env.Stdout, "Hub fingerprint verified%s and pinned: %s\n", via, hk.Fingerprint)
	case herr == nil:
		fmt.Fprintf(env.Stdout, "Hub fingerprint: %s\n  (check that it is the one 'gitsi setup hub' showed; with -hostkey it is verified and pinned automatically)\n", hk.Fingerprint)
	}

	// 2. Key: the given one or ~/.ssh/gitsi_ed25519 (created when missing).
	keyFile, err := ensureKey(ctx, env, *key)
	if err != nil {
		return err
	}

	paired := config.Hub{Host: *host, User: *user, Port: *port, KeyFile: keyFile, Alias: *alias, TunnelHost: *tunnelHost, TunnelCommand: *tunnelCommand}

	// 3. gitsi's configuration
	var hub config.Hub
	another, same, wasHub := false, false, cfg.Role == config.RoleHub
	err = cfg.Update(func(c *config.Config) error {
		now := paired
		same = sameHub(knownHosts, c.Hub, now, hk.Fingerprint)
		another = c.Reserve.Host != "" && c.Hub.Host != "" && c.Hub.Host != now.Host && !same
		now.Addresses = keepAddresses(knownHosts, c.Hub, now, hk.Fingerprint)
		if !now.Tunneled() && same { // pairing again on its network keeps its tunnel
			now.TunnelHost, now.TunnelCommand = c.Hub.TunnelHost, c.Hub.TunnelCommand
		}
		if same && samePath(now.KeyFile, c.Hub.KeyFile) {
			now.PrevKeyFile = c.Hub.PrevKeyFile
		}
		if now.Pairing = c.Hub.Pairing; !same || pinned == "" || pinned != hk.Fingerprint || wasHub {
			now.Pairing = rand.Text()
		}
		hub = now
		c.Role, c.Hub = config.RoleEdge, now
		if c.RemoteName == "" {
			c.RemoteName = "hub"
		}
		return nil
	})
	if err != nil {
		return err
	}
	if via != "" { // another machine may answer at the hub's address: what follows goes through the tunnel at once
		_ = writeRoute(route{Hub: routeKey(hub), Tunnel: true, At: routeNow()})
	}
	// ~/.ssh/config (only gitsi's block is replaced), from what was saved: it may have kept the tunnel. A failure is returned once
	// this machine has finished changing its role.
	sshErr := writeSSHConfig(sshDir, cfg)
	if sshErr == nil {
		fmt.Fprintf(env.Stdout, "Updated %s (alias '%s')\n", filepath.Join(sshDir, "config"), *alias)
		if warning := aliasOverridden(ctx, sshDir, hub); warning != "" {
			fmt.Fprintln(env.Stdout, "Warning: "+warning)
		}
	}
	if wasHub && (len(cfg.Edges) > 0 || preparedByGitsi(realSystem{})) {
		fmt.Fprintln(env.Stdout, "Warning: the edges this machine admitted as a hub can still log in here. As Administrator: 'gitsi setup hub ls' lists them, "+
			"'gitsi setup hub rm <name>' removes one and 'gitsi setup hub -reserve -off' lets nobody in.")
	}
	if wasHub {
		if err := stopHubGateway(ctx); err != nil {
			fmt.Fprintf(env.Stdout, "Warning: the gateway this machine ran as the hub could not be stopped: %v\n", err)
		}
	}
	var forget error
	if same && hk.Fingerprint == "" {
		// the same hub, which does not answer: what this machine knows of it is what may replace it
	} else if self, err := machines.LocalID(); err != nil {
		forget = errors.Join(machines.ForgetHub(), err)
	} else {
		forget = errors.Join(machines.ForgetHub(), machines.Of(cfg).KeepCopy(self, func(c *machines.Copy) {
			if c.Term = 0; !same { // a copy of another hub cannot take the place of this one
				*c = machines.Copy{Kept: c.Kept}
			}
		}))
	}
	if err := forget; err != nil { // what this hub says from now on is what counts
		fmt.Fprintf(env.Stdout, "Warning: what was known of the previous hub could not be forgotten: %v\n", err)
	}
	p, _ := config.Path()
	fmt.Fprintf(env.Stdout, "Configuration saved in %s\n", p)
	if another {
		fmt.Fprintln(env.Stdout, "Warning: this machine was a reserve of its previous hub, and the machines of that one still log in here. As Administrator, "+
			"'gitsi setup hub -reserve' follows the new hub and 'gitsi setup hub -reserve -off' lets nobody in.")
	}

	if sshErr != nil {
		return fmt.Errorf("gitsi's configuration was saved, but not ~/.ssh/config, which git uses: repeat the command: %w", sshErr)
	}

	// 4. Test the connection, through the tunnel when the hub's address does not answer. Until the hub admits this machine, its
	// firewall ignores it or sshd rejects its key.
	t := HubTransport(hub)
	res, err := waitAdmitted(ctx, env, t)
	if err != nil && ctx.Err() != nil {
		return err
	}
	if loggedIn(res, err) {
		fmt.Fprintln(env.Stdout, "Connection to the hub: OK")
		if hub.Tunneled() && !t.Tunneling() { // the way away from home, tried while the user can still fix it here
			start := time.Now()
			if err := tunnelCheck(ctx, hub); err != nil {
				fmt.Fprintf(env.Stdout, "Tunnel to the hub: it does not work yet, so away from this network the hub cannot be reached:\n  %s\n", fault.Line(err))
			} else {
				fmt.Fprintf(env.Stdout, "Tunnel to the hub: OK (%.1f s)\n", time.Since(start).Seconds())
			}
		}
		if herr != nil { // it could not be read before the hub admitted this machine
			if hk, err := VerifyHostKey(ctx, hostScanner, *host, *port, "", ""); err == nil {
				fmt.Fprintf(env.Stdout, "Hub fingerprint: %s\n  (check that it is the one 'gitsi setup hub' showed)\n", hk.Fingerprint)
			}
		}
		learnHub(ctx, env, t)
		return nil
	}
	// Network, host key or configuration: reported with their cause, action and exit code (the config is already saved).
	if fe, ok := fault.As(err); ok && fe.Kind != fault.Auth {
		if awaitsHub(err) && !interactive(env) { // a hub that has not admitted this machine does not answer it
			printHubCommand(env, err, *host, *port, *user, keyFile)
		}
		return fe
	}
	// Unregistered key (or no recognized cause): what is missing is pairing this machine with the hub.
	if !awaitsHub(err) || !interactive(env) { // otherwise it was printed before waiting
		printHubCommand(env, err, *host, *port, *user, keyFile)
	}
	fmt.Fprintln(env.Stdout, "\nWhen it finishes, repeat on this machine the same command.")
	if err != nil {
		fmt.Fprintf(env.Stdout, "Details: %v\n", err)
	} else if s := strings.TrimSpace(res.Stderr); s != "" {
		fmt.Fprintf(env.Stdout, "Details: %s\n", s)
	}
	return nil
}

// keyPath is the key to log in with: the given one or ~/.ssh/gitsi_ed25519. It refuses a path the configuration would refuse.
func keyPath(keyFile string) (string, error) {
	if keyFile == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		keyFile = filepath.Join(home, ".ssh", "gitsi_ed25519")
	}
	return keyFile, config.ValidKeyPath(keyFile)
}

// ensureKey returns the key of keyPath, created when missing.
func ensureKey(ctx context.Context, env *module.Env, keyFile string) (string, error) {
	keyFile, err := keyPath(keyFile)
	if err != nil {
		return "", err
	}
	if exists(keyFile) {
		fmt.Fprintf(env.Stdout, "Key: %s\n", keyFile)
		return keyFile, nil
	}
	fmt.Fprintf(env.Stdout, "Generating SSH key in %s\n", keyFile)
	if err := os.MkdirAll(filepath.Dir(keyFile), 0o700); err != nil {
		return "", err
	}
	if err := sshKeygen(ctx, keyFile); err != nil {
		return "", fmt.Errorf("could not create the key: %w", err)
	}
	return keyFile, nil
}

// waitAdmitted tries to log in. While the hub does not admit this machine and somebody is in front, it prints the command for
// the hub and waits for it.
func waitAdmitted(ctx context.Context, env *module.Env, t *transport.SSHExec) (transport.Result, error) {
	res, err := initConnectionCheck(ctx, t)
	if loggedIn(res, err) || !awaitsHub(err) || !interactive(env) {
		return res, err
	}
	printHubCommand(env, err, t.Host, t.Port, t.User, t.KeyFile)
	fmt.Fprintln(env.Stdout, "\nWaiting for the hub to admit this machine (Ctrl+C to stop; the same command goes on later)...")
	for deadline := time.Now().Add(pairingWait); !loggedIn(res, err) && awaitsHub(err) && time.Now().Before(deadline); {
		select {
		case <-ctx.Done():
			return res, fmt.Errorf("stopped waiting (%w): once the hub admits this machine, run the same command again", ctx.Err())
		case <-time.After(pairingPoll):
		}
		res, err = initConnectionCheck(ctx, t)
	}
	return res, err
}

// How long setup edge waits for the hub to admit it. The pause is long enough not to look like an attack to an sshd that
// penalizes failed logins (OpenSSH 9.8 and later). Variables so tests do not wait.
var (
	pairingWait = 15 * time.Minute
	pairingPoll = 10 * time.Second
)

// interactive reports whether somebody is in front of the command: only then setup edge waits. Both ends count,
// because on Windows an empty input (NUL) also looks like a console. A variable for tests.
var interactive = func(env *module.Env) bool {
	in, ok := env.Stdin.(*os.File)
	return ok && progress.IsTerminal(in) && progress.IsTerminal(env.Stdout)
}

func loggedIn(res transport.Result, err error) bool {
	return err == nil && transport.LoggedIn(res)
}

// awaitsHub reports whether err is what a hub that does not admit this machine yet looks like.
func awaitsHub(err error) bool {
	fe, ok := fault.As(err)
	return ok && (fe.Kind == fault.Auth || fe.Kind == fault.Unreachable)
}

// printHubCommand gives the exact command that admits this machine, to run on the hub.
func printHubCommand(env *module.Env, cause error, host string, port int, user, keyFile string) {
	if fe, ok := fault.As(cause); ok && fe.Kind == fault.Unreachable {
		fmt.Fprintf(env.Stdout, "\n%s does not answer: it may be off or on another network, or its firewall may not admit this machine yet.\n", host)
	} else {
		fmt.Fprintln(env.Stdout, "\nCould not log in yet: this machine's key still has to be registered on the hub.")
	}
	pubText := "<public key>"
	if pub, err := os.ReadFile(keyFile + ".pub"); err == nil {
		pubText = strings.TrimSpace(string(pub))
	}
	machine, account := watch.LocalIdentity()
	portFlag := ""
	if port != 0 {
		portFlag = fmt.Sprintf(" -port %d", port)
	}
	fmt.Fprintf(env.Stdout, "\nOn the hub (%s), as Administrator:\n  gitsi setup hub -host %s -edge %s@%s -edge-ip %s -public-key \"%s\" -user %s%s\n",
		host, host, account, machine, localIPToward(host, port), pubText, user, portFlag)
}

// learnHub asks the hub for its folder layout, which the hub decides, and caches it (no foreign paths in this configuration).
func learnHub(ctx context.Context, env *module.Env, t *transport.SSHExec) {
	r := &hubview.Resolver{Transport: t, Config: env.Config, Greeted: learnPaired(env.Config.Hub)}
	lay, a, err := r.Announce(ctx)
	if err != nil {
		fmt.Fprintf(env.Stdout, "The hub's layout could not be learned yet: %s\n", fault.Line(err))
		return
	}
	version := ""
	if a.Version != "" {
		version = "; its gitsi is " + a.Version
	}
	fmt.Fprintf(env.Stdout, "Hub layout (decided by the hub%s):\n", version)
	printLayout(env.Stdout, lay)
	pointClones(ctx, env, lay.Repos)
	if a.OS != "" {
		// how later commands start in the hub's shell (PowerShell or sh); a failure only means it is learned again next setup
		if err := env.Config.Update(func(c *config.Config) error { c.Hub.OS = a.OS; return nil }); err != nil {
			fmt.Fprintf(env.Stderr, "could not save the hub's system (%s): %v\n", a.OS, err)
		}
	}
}

// confirmNoLongerHub asks before turning a hub into an edge: its edges would stop finding it.
func confirmNoLongerHub(env *module.Env) error {
	if !prompt.Confirm(env.Stdin, env.Stdout, "This machine is a HUB, and 'setup edge' is for the machine that uses one: it would stop being a hub and its edges would lose it.\nTo take what it holds to the new hub: gitsi setup move.\nContinue?") {
		return errors.New("cancelled: nothing was changed (with -yes it does not ask)")
	}
	return nil
}

func exists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// hostScanner gets the key the hub presents; a variable so tests can replace it.
var hostScanner Scanner = SystemScanner

// tunnelCheck logs in to hub through its tunnel, whatever answers; a variable for tests.
var tunnelCheck = func(ctx context.Context, hub config.Hub) error { return transport.Login(ctx, hubssh.Tunnel(hub)) }

// initConnectionCheck keeps setup's final connection check replaceable in tests.
var initConnectionCheck = func(ctx context.Context, t *transport.SSHExec) (transport.Result, error) {
	return t.Run(ctx, transport.LoginProbe)
}

// localIPToward returns the IP this machine uses toward the hub (the one the hub will see), to give the complete command. It
// sends nothing: connecting a UDP socket only consults the routing table.
func localIPToward(host string, port int) string {
	if port == 0 {
		port = 22
	}
	c, err := net.Dial("udp", net.JoinHostPort(host, fmt.Sprint(port)))
	if err != nil {
		return "<this-machine-ip>"
	}
	defer c.Close()
	if a, ok := c.LocalAddr().(*net.UDPAddr); ok && a.IP != nil {
		return a.IP.String()
	}
	return "<this-machine-ip>"
}

// hostKeyFailure is the error of a -hostkey check that did not pass. A key that could not be read means the hub did not answer:
// it is reported as unreachable, with ssh-keyscan's own words, instead of a bare exit status.
func hostKeyFailure(err error, host string, port int) error {
	if _, ok := fault.As(err); ok {
		return err // a different fingerprint, or another key already pinned for that host
	}
	if errors.Is(err, ErrUnreadableKey) {
		return &fault.Error{Kind: fault.Unreachable, Err: err,
			Msg: fmt.Sprintf("could not read the host key of the hub at %s:%d: %v", host, portOr22(port), strings.TrimPrefix(err.Error(), ErrUnreadableKey.Error()+": ")),
			Hint: "check that the hub is on, that sshd runs there ('gitsi setup hub' starts it), that it is reachable from this network " +
				"(a VPN may hide the local network) and that its firewall admits this machine; nothing was saved. Details: gitsi check"}
	}
	if fe := fault.Classify(err.Error(), fault.Where{Host: host}); fe != nil {
		return fe
	}
	return err
}

// pairAgain is the command that pairs an edge with a hub. It always has the port: without it, setup edge keeps the one it had.
func pairAgain(h config.Hub) string {
	return fmt.Sprintf("gitsi setup edge -host %s -user %s -port %d", h.Host, h.User, portOr22(h.Port))
}
