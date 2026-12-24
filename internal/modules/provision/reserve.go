package provision

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/fault"
	"github.com/ShizukaJiku/gitsi/internal/hubop"
	"github.com/ShizukaJiku/gitsi/internal/hubssh"
	"github.com/ShizukaJiku/gitsi/internal/layout"
	"github.com/ShizukaJiku/gitsi/internal/machines"
	"github.com/ShizukaJiku/gitsi/internal/module"
	"github.com/ShizukaJiku/gitsi/internal/policy"
	"github.com/ShizukaJiku/gitsi/internal/safe"
	"github.com/ShizukaJiku/gitsi/internal/transport"
	"github.com/ShizukaJiku/gitsi/internal/version"
	"github.com/ShizukaJiku/gitsi/internal/watch"
)

// `setup hub -reserve` leaves an edge ready to become the hub, and to be entered from the other machines meanwhile: its SSH server
// admits the hub and the edges the hub admits. It stays an edge. Running it again follows what the hub admits now.

const (
	reserveAdmittedOp = "setup.reserve-admitted"
	reserveLoginOp    = "setup.reserve-login"
)

// defaultTunnelCommand reaches a tunnel with gitsi itself (D49).
const defaultTunnelCommand = "gitsi tunnel-proxy %h"

// admittedEdge is one machine to admit, as the hub knows it.
type admittedEdge struct {
	Name      string   `json:"name"`
	Addresses []string `json:"addresses,omitempty"` // none: registered without a name, so nobody knows them
	PublicKey string   `json:"public_key"`
}

type reserveAdmitted struct {
	Hub      admittedEdge   `json:"hub"` // the hub itself, which logs in to the reserve; the edge knows its addresses
	Edges    []admittedEdge `json:"edges"`
	Firewall []string       `json:"firewall"`          // everything the hub's firewall admits
	Skipped  []string       `json:"skipped,omitempty"` // keys whose line has options gitsi does not copy
}

// reserveLogin is the reserve as it introduces itself; the hub keeps it only once it logged in. Without How, it is one no longer.
type reserveLogin struct {
	Me  machines.Machine `json:"me"`
	How machines.Reserve `json:"how"`
}

// hubMachine is the hub's own system; a variable for tests.
var hubMachine = func() (System, error) {
	if runtime.GOOS != "windows" {
		return nil, errors.New("only a Windows hub can prepare a reserve for now")
	}
	return realSystem{out: io.Discard}, nil
}

func hubReserveAdmitted(ctx context.Context, env *module.Env, _ json.RawMessage, _ func(hubop.Event)) (any, error) {
	sys, err := hubMachine()
	if err != nil {
		return nil, err
	}
	user, err := admittedUser(sys, hubUserOptions("").ProgramData)
	if err != nil {
		return nil, fmt.Errorf("could not read which user sshd admits: %w", err)
	}
	file, _, err := authorizedKeysFile(ctx, sys, hubUserOptions(user))
	if err != nil {
		return nil, err
	}
	b, err := sys.ReadFile(file)
	if err != nil {
		return nil, fmt.Errorf("could not read the authorized keys %s: %w", file, err)
	}
	res := reserveAdmitted{}
	if res.Firewall, err = admittedAddresses(ctx, sys); err != nil {
		return nil, err
	}
	lines := map[string]string{}
	for l := range strings.Lines(string(b)) {
		if fp, err := Fingerprint(l); err == nil {
			lines[fp] = strings.TrimSpace(l)
		}
	}
	for _, r := range hubEdges(env.Config.Edges, string(b), true) {
		switch {
		case r.Missing: // removed by hand from authorized_keys: it does not log in here either
		case (HubOptions{EdgeIP: "192.0.2.1", PublicKey: lines[r.Key], User: "x", Port: 22}).Validate() != nil:
			res.Skipped = append(res.Skipped, r.Name)
		default:
			res.Edges = append(res.Edges, admittedEdge{Name: r.Name, Addresses: r.Addresses, PublicKey: lines[r.Key]})
		}
	}
	quiet := *env
	quiet.Stdout = io.Discard // the real one carries the answer
	key, err := ensureKey(ctx, &quiet, env.Config.Hub.KeyFile)
	if err != nil {
		return nil, err
	}
	line, _, err := pubBlob(key + ".pub")
	res.Hub = admittedEdge{Name: localName(), PublicKey: line}
	return res, err
}

// hubReserveLogin logs in to the reserve from the hub: the only proof that its firewall, its SSH server and the hub's key work.
func hubReserveLogin(ctx context.Context, env *module.Env, raw json.RawMessage, _ func(hubop.Event)) (any, error) {
	var a reserveLogin
	if err := hubop.Args(raw, &a); err != nil {
		return nil, err
	}
	if a.How == (machines.Reserve{}) { // setup hub -reserve -off
		if err := a.Me.Valid(); err != nil {
			return nil, &hubop.Error{Code: hubop.CodeInvalid, Message: "invalid machine: " + err.Error()}
		}
		return struct{}{}, machines.Of(env.Config).SetReserve(a.Me, a.How)
	}
	if err := errors.Join(a.Me.Valid(), a.How.Valid()); err != nil {
		return nil, &hubop.Error{Code: hubop.CodeInvalid, Message: "invalid reserve: " + err.Error()}
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	if _, err := VerifyHostKey(ctx, hostScanner, a.How.Host, a.How.Port, a.How.HostKey, filepath.Join(home, ".ssh", "known_hosts")); err != nil {
		if fe, ok := fault.As(err); ok && fe.Kind == fault.HostKey { // its hint is for the machine that has that file, the hub
			err = &hubop.Error{Code: hubop.CodeFailed, Message: fe.Msg + ". If this machine was reinstalled, on the hub: ssh-keygen -R " + transport.HostKeyName(a.How.Host, a.How.Port) + ", and here repeat the command"}
		}
		return nil, err
	}
	key, err := keyPath(env.Config.Hub.KeyFile)
	if err != nil {
		return nil, err
	}
	res, err := initConnectionCheck(ctx, hubssh.New(config.Hub{Host: a.How.Host, User: a.How.User, Port: a.How.Port, KeyFile: key}))
	if err == nil && !loggedIn(res, nil) {
		err = fmt.Errorf("unexpected answer: %s", lastLine(res.Stdout+"\n"+res.Stderr))
	}
	if err != nil {
		return nil, err
	}
	return struct{}{}, machines.Of(env.Config).SetReserve(a.Me, a.How)
}

// localName is this machine as the hub registers it.
func localName() string {
	machine, user := watch.LocalIdentity()
	return user + "@" + machine
}

// hubIPs are the addresses this edge knows of its hub.
func hubIPs(ctx context.Context, h config.Hub) []string {
	var list []string
	for _, host := range append([]string{h.Host}, h.Addresses...) {
		ips := []net.IP{net.ParseIP(host)}
		if ips[0] == nil {
			ips, _ = net.DefaultResolver.LookupIP(ctx, "ip", host)
		}
		for _, ip := range ips {
			if a := ip.String(); validEdgeAddr(a) {
				list = union(list, a)
			}
		}
	}
	return list
}

// ownKeys are the fingerprints of the keys this machine logs in to its hub with.
func ownKeys(hub config.Hub) map[string]bool {
	own := map[string]bool{}
	for _, k := range []string{hub.KeyFile, hub.PrevKeyFile} {
		if k == "" {
			continue
		}
		if line, _, err := pubBlob(k + ".pub"); err == nil {
			if fp, err := Fingerprint(line); err == nil {
				own[fp] = true
			}
		}
	}
	return own
}

// toAdmit are the machines the reserve admits: the hub and its other edges. This machine is not one of them, whatever key of its
// own the hub still holds.
func toAdmit(a reserveAdmitted, hub config.Hub, hubAddresses []string) ([]admittedEdge, error) {
	skip := ownKeys(hub) // by fingerprint: what is left out
	a.Hub.Addresses = hubAddresses
	usable := func(addresses []string) []string { // a rule may hold keywords or ranges setup hub does not write
		return slices.DeleteFunc(slices.Clone(addresses), func(s string) bool { return !validEdgeAddr(s) })
	}
	var list []admittedEdge
	for _, e := range append([]admittedEdge{a.Hub}, a.Edges...) {
		fp, err := Fingerprint(e.PublicKey)
		if err != nil {
			return nil, fmt.Errorf("the hub sent an invalid key for %q: %w", e.Name, err)
		}
		if own := strings.EqualFold(e.Name, localName()); skip[fp] || own {
			skip[fp] = true
			continue
		}
		skip[fp] = true // once is enough: the hub may admit its own key too
		if e.Addresses = usable(e.Addresses); len(e.Addresses) == 0 {
			if e.Addresses = usable(a.Firewall); len(e.Addresses) == 0 {
				return nil, fmt.Errorf("the hub knows no address of %s: give it one there, with gitsi setup hub -edge %s -edge-ip <its-ip> and its key", e.Name, e.Name)
			}
		}
		list = append(list, e)
	}
	return list, nil
}

// quietSystem keeps SetupHub's step by step for the first machine only.
type quietSystem struct{ System }

func (quietSystem) Logf(string, ...any) {}

// setupReserve is `setup hub -reserve`. host is this machine's address as the others reach it.
func setupReserve(ctx context.Context, env *module.Env, sys System, opts HubOptions, host, tunnel string, dry bool) error {
	hub, out := env.Config.Hub, env.Stdout
	switch {
	case env.Config.Role == config.RoleHub:
		return errors.New("this machine is the hub: run 'setup hub -reserve' on the edge that may replace it")
	case hub.Host == "":
		return errors.New("this machine has no hub yet: gitsi setup edge -host <hub-ip> -user <user-on-the-hub>")
	}
	if tunnel == "" {
		tunnel = env.Config.Reserve.TunnelHost // checked again
	}
	if tunnel != "" {
		if err := safe.Host(tunnel); err != nil {
			return fmt.Errorf("-tunnel: %w", err)
		}
		if strings.EqualFold(tunnel, hub.TunnelHost) {
			return errors.New("-tunnel is the host of a tunnel to THIS machine, and that one leads to the hub: a reserve needs its own")
		}
	}
	if err := errors.Join(safe.Name("user", opts.User), safe.Host(host)); err != nil {
		return fmt.Errorf("%w (this machine's address, as the others reach it, goes in -host)", err)
	}
	var a reserveAdmitted
	if err := env.CallHub(ctx, reserveAdmittedOp, nil, &a, nil); err != nil {
		return fmt.Errorf("nothing was changed: %w", err)
	}
	ips := hubIPs(ctx, hub)
	if len(ips) == 0 {
		return fmt.Errorf("nothing was changed: no address is known for the hub %s", hub.Host)
	}
	list, err := toAdmit(a, hub, ips)
	if err != nil {
		return fmt.Errorf("nothing was changed: %w", err)
	}
	// Everything is checked before the first change: one bad entry would leave the SSH server open for only some of them.
	fingerprints := make([]string, len(list))
	fmt.Fprintf(out, "This machine stays an edge, with its SSH server on (port %d, keys only) for these machines, as %s:\n", opts.Port, opts.User)
	for i, e := range list {
		opts.EdgeIP, opts.PublicKey = strings.Join(e.Addresses, ","), e.PublicKey
		if err := opts.Validate(); err != nil {
			return fmt.Errorf("nothing was changed: %s: %w", e.Name, err)
		}
		fingerprints[i], _ = Fingerprint(e.PublicKey)
		fmt.Fprintln(out, watch.Printable(fmt.Sprintf("  %-32s %s", e.Name, strings.Join(e.Addresses, ", ")), 300))
	}
	for _, name := range a.Skipped {
		fmt.Fprintln(out, watch.Printable(fmt.Sprintf("Warning: %s is left out: its line in the hub's authorized keys has options gitsi does not copy", name), 300))
	}
	if dry {
		fmt.Fprintln(out, "\nNothing was changed (-dry-run).")
		return nil
	}

	if err := dropStale(ctx, env, sys, opts, fingerprints); err != nil {
		return err
	}
	fmt.Fprintln(out)
	step := sys
	for i, e := range list {
		opts.EdgeIP, opts.PublicKey = strings.Join(e.Addresses, ","), e.PublicKey
		if err := SetupHub(ctx, step, opts); err != nil {
			return fmt.Errorf("admitting %s: %w", e.Name, err)
		}
		err := env.Config.Update(func(c *config.Config) error { // one by one: a run that is cut leaves what it admitted on record
			recordEdge(c, e.Name, fingerprints[i], opts.addresses())
			c.Reserve.Host, c.Reserve.Port = host, opts.Port
			return nil
		})
		if err != nil {
			return err
		}
		step = quietSystem{sys}
	}
	_ = policy.Audit(env.Config.Policy, "setup.reserve", host)
	warnOpenRules(ctx, env, sys)
	warnUnknownKeys(ctx, env, sys, opts)

	hostKey, err := hubHostFingerprint(sys, opts.ProgramData)
	if err != nil {
		return fmt.Errorf("could not read this machine's host key: %w", err)
	}
	id, err := machines.LocalID()
	if err != nil {
		return err
	}
	how := machines.Reserve{Reserve: config.Reserve{Host: host, Port: opts.Port}, User: opts.User, HostKey: hostKey}
	if err := publishOwn(env.Config); err != nil {
		return fmt.Errorf("this machine lets the others in, but gitsi could not be left where the hub runs it to copy here; run this again: %w", err)
	}
	fmt.Fprintln(out, "\nChecking it from outside:")
	var terr error // the hub is asked anyway: without a tunnel this machine still serves the edges on its network
	if tunnel != "" {
		if terr = tunnelLeadsHere(ctx, hub.TunnelCommand, tunnel, how); terr == nil {
			how.TunnelHost = tunnel
		}
	}
	login := reserveLogin{Me: machines.Machine{ID: id, Name: localName(), Version: version.Version}, How: how}
	if err := env.CallHub(ctx, reserveLoginOp, login, &struct{}{}, nil); err != nil {
		return errors.Join(fmt.Errorf("this machine is prepared, but the hub could not log in to it at %s: run this again on the hub's network, or with -host <the address the hub reaches>: %w", host, err), terr)
	}
	fmt.Fprintf(out, "  the hub logs in to %s: OK. It introduces this machine to the other edges\n", host)
	if terr != nil {
		return terr
	}
	if tunnel == "" {
		fmt.Fprintln(out, "  tunnel: none. An edge on another network cannot reach this machine; to give it one: docs/TUNNEL.md, then this command with -tunnel <host>")
		return nil
	}
	fmt.Fprintf(out, "  the tunnel %s leads here: OK\n", tunnel)
	return env.Config.Update(func(c *config.Config) error { c.Reserve.TunnelHost = tunnel; return nil })
}

// endReserve is `setup hub -reserve -off`: the SSH server this machine opened as a reserve closes, and the hub forgets it as one.
// Running it again finishes what failed.
func endReserve(ctx context.Context, env *module.Env, sys System, dry bool) error {
	isHub := errors.New("this machine is the hub: move the hub first, with 'gitsi move here' on another machine")
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	programData := hubUserOptions("").ProgramData
	if _, err := sys.ReadFile(filepath.Join(programData, "ssh", "sshd_config")); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("nothing was changed: what 'gitsi setup hub -reserve' left could not be read: %w", err)
	}
	user, err := admittedUser(sys, programData)
	if err != nil {
		return fmt.Errorf("could not read which user sshd admits: %w", err)
	}
	opts, edges := hubUserOptions(user), env.Config.Edges
	// it may have been prepared for another account, whose configuration then has what it is and the machines it admits
	mine, account := self(env), identity{}
	switch profile, err := profileOf(ctx, sys, user); {
	case strings.EqualFold(user, mine.user) || err != nil: // or that account is no longer there
		if mine.cfg.Role == config.RoleHub {
			return isHub
		}
	default:
		if _, err := actAs(ctx, env, sys, user); err != nil {
			return fmt.Errorf("nothing was changed: %w", err)
		}
		account, opts.UserProfile, edges = self(env), profile, env.Config.Edges
		if err := mine.use(env); err != nil {
			return err
		}
		// when the hub went elsewhere, the account that paired this machine with it knows before that one
		paired := mine.cfg.Role != config.RoleHub && mine.cfg.Hub.Host != "" && !isThisMachine(ctx, mine.cfg.Hub.Host)
		// 5.3 recorded that it is the hub only for whoever prepared it
		unaware := account.cfg.Hub.Host == "" && account.cfg.Reserve.Host == ""
		if account.cfg.Role == config.RoleHub && !paired || mine.cfg.Role == config.RoleHub && unaware {
			return isHub
		}
	}
	list, _ := uninstaller{home: home, programData: programData, sys: sys}.hubSteps()
	if len(list) > 0 && len(edges) > 0 {
		keys := step{"remove the keys of the machines it admitted", func(ctx context.Context) error {
			file, text, isAdmin, err := reserveKeys(ctx, sys, opts)
			if err != nil {
				return err
			}
			kept := text
			for _, e := range edges {
				kept = withoutKey(kept, e.Key)
			}
			if kept == text {
				return nil
			}
			if err := sys.WriteFile(file, []byte(kept)); err != nil {
				return err
			}
			return restrictKeys(ctx, sys, file, user, isAdmin)
		}}
		list = slices.Insert(list, 1, keys) // once sshd is stopped
	}
	fmt.Fprintln(env.Stdout, "This machine stays an edge and stops being a reserve:")
	for _, s := range list {
		fmt.Fprintln(env.Stdout, "  - "+s.what)
	}
	fmt.Fprintln(env.Stdout, "  - tell the hub, which stops copying here")
	if dry {
		fmt.Fprintln(env.Stdout, "\nNothing was changed (-dry-run).")
		return nil
	}
	for _, s := range list {
		if err := s.do(ctx); err != nil {
			return fmt.Errorf("%s: %w. Run this again to finish", s.what, err)
		}
	}
	err = env.Config.Update(func(c *config.Config) error {
		c.Reserve, c.Edges = config.Reserve{}, nil
		return nil
	})
	if err != nil {
		return err
	}
	id, err := machines.LocalID()
	if err != nil {
		return err
	}
	if account.cfg != nil && (len(account.cfg.Edges) > 0 || account.cfg.Reserve.Host != "") {
		err := account.use(env)
		if err == nil && account.cfg.Reserve.Host != "" { // the hub knows the reserve by that account's
			id, err = machines.LocalID()
		}
		if err == nil {
			err = account.cfg.Update(func(c *config.Config) error {
				c.Reserve, c.Edges = config.Reserve{}, nil
				return nil
			})
		}
		if err := errors.Join(err, mine.use(env)); err != nil {
			return err
		}
	}
	_ = policy.Audit(env.Config.Policy, "setup.reserve-off", "")
	fmt.Fprintf(env.Stdout, "No other machine logs in here now. What the hub copied, private values included, stays in %s\n", layout.ForHub(env.Config, home).Home)
	me := machines.Machine{ID: id, Name: localName(), Version: version.Version}
	if err := env.CallHub(ctx, reserveLoginOp, reserveLogin{Me: me}, &struct{}{}, nil); err != nil {
		return fmt.Errorf("the hub was not told, and it still counts on this machine: run this again when it answers, or remove it there with gitsi setup hub rm: %w", err)
	}
	fmt.Fprintln(env.Stdout, "The hub no longer counts on it: OK")
	return nil
}

// tunnelLeadsHere reads the host key behind the tunnel: it must be this machine's own.
func tunnelLeadsHere(ctx context.Context, command, tunnel string, own machines.Reserve) error {
	if command == "" {
		command = defaultTunnelCommand
	}
	res, err := VerifyHostKey(ctx, tunnelScanner(tunnel, command, own.User), own.Host, own.Port, "", "")
	if err == nil && res.Fingerprint != own.HostKey {
		err = fmt.Errorf("another machine answers behind it (host key %s; this one's is %s)", res.Fingerprint, own.HostKey)
	}
	if err != nil {
		return fmt.Errorf("this machine is prepared, but its tunnel %s does not work: %w", tunnel, err)
	}
	return nil
}

// reserveKeys reads the keys sshd admits on this machine.
func reserveKeys(ctx context.Context, sys System, opts HubOptions) (file, text string, isAdmin bool, err error) {
	file, isAdmin, err = authorizedKeysFile(ctx, sys, opts)
	if err != nil {
		return "", "", false, err
	}
	b, err := sys.ReadFile(file)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", "", false, fmt.Errorf("could not read the authorized keys %s: %w", file, err)
	}
	return file, string(b), isAdmin, nil
}

// dropStale removes the machines this one admitted and the hub no longer does.
func dropStale(ctx context.Context, env *module.Env, sys System, opts HubOptions, keep []string) error {
	for _, e := range slices.Clone(env.Config.Edges) {
		if slices.Contains(keep, e.Key) {
			continue
		}
		file, text, isAdmin, err := reserveKeys(ctx, sys, opts)
		if err != nil {
			return err
		}
		restrict := func() error { return restrictKeys(ctx, sys, file, opts.User, isAdmin) }
		if err := removeHubEdge(ctx, env, sys, hubEdges(env.Config.Edges, text, true), e.Key, file, text, restrict); err != nil {
			return fmt.Errorf("removing %s, which the hub no longer admits: %w", e.Name, err)
		}
	}
	return nil
}

// warnUnknownKeys names the keys that log in here and neither the hub nor gitsi knows. They may be the user's own.
func warnUnknownKeys(ctx context.Context, env *module.Env, sys System, opts HubOptions) {
	_, text, _, err := reserveKeys(ctx, sys, opts)
	if err != nil {
		fmt.Fprintf(env.Stdout, "Warning: %v\n", err)
		return
	}
	own := ownKeys(env.Config.Hub)
	for _, r := range hubEdges(env.Config.Edges, text, true) {
		if len(r.Addresses) == 0 && !own[r.Key] {
			fmt.Fprintln(env.Stdout, watch.Printable(fmt.Sprintf("Warning: this machine also accepts a key the hub does not know, '%s'. To remove it: gitsi setup hub rm %s", r.Name, r.Key), 300))
		}
	}
}
