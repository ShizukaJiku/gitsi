package provision

import (
	"bufio"
	"context"
	"errors"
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
	"github.com/ShizukaJiku/gitsi/internal/module"
	"github.com/ShizukaJiku/gitsi/internal/progress"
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
	if err := fs.Parse(args); err != nil {
		return err
	}

	cfg := env.Config
	if *host == "" || *user == "" {
		return errors.New("usage: gitsi setup edge -host <hub-ip> -user <user-on-the-hub> [-hostkey SHA256:...]")
	}
	for _, c := range []error{safe.Name("host", *host), safe.Name("user", *user), safe.Name("alias", *alias)} {
		if c != nil {
			return c
		}
	}
	if *port < 0 || *port > 65535 {
		return fmt.Errorf("invalid port: %d (0-65535; 0 = 22)", *port)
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
	hk, herr := VerifyHostKey(ctx, hostScanner, *host, *port, *hostKey, filepath.Join(sshDir, "known_hosts"))
	switch {
	case herr != nil && *hostKey != "":
		return hostKeyFailure(herr, *host, *port)
	case hk.Pinned:
		fmt.Fprintf(env.Stdout, "Hub fingerprint verified and pinned: %s\n", hk.Fingerprint)
	case herr == nil:
		fmt.Fprintf(env.Stdout, "Hub fingerprint: %s\n  (check that it is the one 'gitsi setup hub' showed; with -hostkey it is verified and pinned automatically)\n", hk.Fingerprint)
	}

	// 2. Key: the given one or ~/.ssh/gitsi_ed25519 (created when missing).
	keyFile, err := ensureKey(ctx, env, *key)
	if err != nil {
		return err
	}

	// 2b. ~/.ssh/config (only gitsi's block is replaced)
	if err := writeSSHConfig(sshDir, &config.Config{Hub: config.Hub{Host: *host, User: *user, Port: *port, KeyFile: keyFile, Alias: *alias}}); err != nil {
		return err
	}
	fmt.Fprintf(env.Stdout, "Updated %s (alias '%s')\n", filepath.Join(sshDir, "config"), *alias)

	// 3. gitsi's configuration
	err = cfg.Update(func(c *config.Config) error {
		now := config.Hub{Host: *host, User: *user, Port: *port, KeyFile: keyFile, Alias: *alias}
		now.Addresses = keepAddresses(filepath.Join(sshDir, "known_hosts"), c.Hub, now, hk.Fingerprint)
		c.Role, c.Hub = config.RoleEdge, now
		if c.RemoteName == "" {
			c.RemoteName = "hub"
		}
		return nil
	})
	if err != nil {
		return err
	}
	p, _ := config.Path()
	fmt.Fprintf(env.Stdout, "Configuration saved in %s\n", p)

	// 4. Test the connection. Until the hub admits this machine, its firewall ignores it or sshd rejects its key.
	t := hubssh.New(config.Hub{Host: *host, User: *user, Port: *port, KeyFile: keyFile})
	res, err := waitAdmitted(ctx, env, t)
	if err != nil && ctx.Err() != nil {
		return err
	}
	if loggedIn(res, err) {
		fmt.Fprintln(env.Stdout, "Connection to the hub: OK")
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

// ensureKey returns the key to log in with: the given one or ~/.ssh/gitsi_ed25519, created when missing.
func ensureKey(ctx context.Context, env *module.Env, keyFile string) (string, error) {
	if keyFile == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		keyFile = filepath.Join(home, ".ssh", "gitsi_ed25519")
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
	return err == nil && strings.Contains(res.Stdout, "gitsi-ok")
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
	r := &hubview.Resolver{Transport: t, Config: env.Config}
	lay, a, err := r.Announce(ctx)
	if err != nil {
		fmt.Fprintf(env.Stdout, "The hub's layout could not be learned yet: %s\n", describe(err))
		return
	}
	version := ""
	if a.Version != "" {
		version = "; its gitsi is " + a.Version
	}
	fmt.Fprintf(env.Stdout, "Hub layout (decided by the hub%s):\n", version)
	printLayout(env.Stdout, lay)
	if a.OS != "" {
		// how later commands start in the hub's shell (PowerShell or sh); a failure only means it is learned again next setup
		if err := env.Config.Update(func(c *config.Config) error { c.Hub.OS = a.OS; return nil }); err != nil {
			fmt.Fprintf(env.Stderr, "could not save the hub's system (%s): %v\n", a.OS, err)
		}
	}
}

// confirmNoLongerHub asks before turning a hub into an edge: its edges would stop finding it.
func confirmNoLongerHub(env *module.Env) error {
	if !ask(env, "This machine is a HUB, and 'setup edge' is for the machine that uses one: it would stop being a hub and its edges would lose it.\nTo take what it holds to the new hub: gitsi setup move.\nContinue?") {
		return errors.New("cancelled: nothing was changed (with -yes it does not ask)")
	}
	return nil
}

// ask asks a yes/no question; anything but yes is no.
func ask(env *module.Env, question string) bool {
	fmt.Fprint(env.Stdout, question+" (y/N): ")
	line := ""
	if env.Stdin != nil {
		line, _ = bufio.NewReader(env.Stdin).ReadString('\n')
	}
	a := strings.ToLower(strings.TrimSpace(line))
	return a == "y" || a == "yes"
}

func exists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// hostScanner gets the key the hub presents; a variable so tests can replace it.
var hostScanner Scanner = SystemScanner

// initConnectionCheck keeps setup's final connection check replaceable in tests.
var initConnectionCheck = func(ctx context.Context, t *transport.SSHExec) (transport.Result, error) {
	return t.Run(ctx, "echo gitsi-ok")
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
