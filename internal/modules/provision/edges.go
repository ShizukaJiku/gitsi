package provision

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/ident"
	"github.com/ShizukaJiku/gitsi/internal/layout"
	"github.com/ShizukaJiku/gitsi/internal/machines"
	"github.com/ShizukaJiku/gitsi/internal/module"
	"github.com/ShizukaJiku/gitsi/internal/safe"
	"github.com/ShizukaJiku/gitsi/internal/watch"
	"github.com/ShizukaJiku/gitsi/internal/winps"
)

// The edges a hub admits: each one has a key in authorized_keys and an address in the firewall rule. The hub's configuration
// (config.Edges) only says which key and addresses belong to whom, so that one edge can be removed without touching the others.

// firewallAddrRe is what Windows lists in a rule besides "Any": addresses, masks, ranges and its keywords. They go back into a script.
var firewallAddrRe = regexp.MustCompile(`^([0-9A-Fa-f.:/-]+|LocalSubnet[46]?)$`)

// localAddresses are this machine's IPs; a variable so tests can replace it.
var localAddresses = func() []net.IP {
	addrs, _ := net.InterfaceAddrs()
	var ips []net.IP
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok {
			ips = append(ips, n.IP)
		}
	}
	return ips
}

// isThisMachine reports whether host (an IP or a name) is an address of this machine.
func isThisMachine(ctx context.Context, host string) bool {
	if name, err := os.Hostname(); err == nil && strings.EqualFold(name, host) {
		return true
	}
	targets := []net.IP{net.ParseIP(host)}
	if targets[0] == nil {
		ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		targets, _ = net.DefaultResolver.LookupIP(ctx, "ip", host)
	}
	return slices.ContainsFunc(localAddresses(), func(own net.IP) bool {
		return slices.ContainsFunc(targets, own.Equal)
	})
}

// admittedAddresses reads the addresses gitsi's firewall rule lets in (none when the rule does not exist). A rule opened to
// everyone ("Any") counts as none: gitsi's rule is always limited.
func admittedAddresses(ctx context.Context, sys System) ([]string, error) {
	out, err := sys.PowerShell(ctx, winps.SSHRuleAddresses)
	if err != nil {
		return nil, fmt.Errorf("could not read which machines the firewall already admits: %w", err)
	}
	var list []string
	for _, a := range strings.Fields(out) {
		if ip, mask, ok := strings.Cut(a, "/"); ok { // Windows gives 10.0.0.0/255.255.255.0 back for 10.0.0.0/24
			if m := net.ParseIP(mask).To4(); m != nil {
				ones, _ := net.IPMask(m).Size()
				a = fmt.Sprintf("%s/%d", ip, ones)
			}
		}
		if firewallAddrRe.MatchString(a) {
			list = append(list, a)
		}
	}
	return list, nil
}

// union appends to list what it lacks of more.
func union(list []string, more ...string) []string {
	out := slices.Clone(list)
	for _, a := range more {
		if !slices.Contains(out, a) {
			out = append(out, a)
		}
	}
	return out
}

// sshRules leaves in $rules the firewall rules of ssh that there are, gitsi's and OpenSSH's.
const sshRules = `$rules = @(Get-NetFirewallRule -Name 'gitsi-ssh*','OpenSSH-Server-In-TCP*' -ErrorAction SilentlyContinue | Where-Object { $_.Name -in 'gitsi-ssh','OpenSSH-Server-In-TCP' })
`

// admitScript limits gitsi's rule to addresses and removes OpenSSH's, open to everyone; with none, nobody gets in. A rule that exists is
// changed and not made again: a failure in between would leave every edge out, and forget which they were. It asks for names with *
// because an exact one that is missing makes powershell.exe exit with 1, also with SilentlyContinue, and then takes only its own.
func admitScript(port int, addresses []string) string {
	if len(addresses) == 0 {
		return sshRules + "$rules | Remove-NetFirewallRule\n"
	}
	rule := fmt.Sprintf("-Direction Inbound -Protocol TCP -LocalPort %d -Action Allow -RemoteAddress '%s' -Profile Any -Enabled True", port, strings.Join(addresses, "','"))
	return `$ErrorActionPreference = 'Stop'
` + sshRules + `if ($rules.Name -contains 'gitsi-ssh') { Set-NetFirewallRule -Name 'gitsi-ssh' ` + rule + ` }
else { New-NetFirewallRule -Name 'gitsi-ssh' -DisplayName 'gitsi SSH (edge only)' ` + rule + ` | Out-Null }
$rules | Where-Object { $_.Name -eq 'OpenSSH-Server-In-TCP' } | Remove-NetFirewallRule`
}

// authorizedKeysFile says where sshd looks for User's keys. The group is found by SID, because its name is localized
// ("Administradores" on a Spanish Windows).
func authorizedKeysFile(ctx context.Context, sys System, o HubOptions) (file string, isAdmin bool, err error) {
	out, err := sys.PowerShell(ctx, fmt.Sprintf(`(Get-LocalGroupMember -SID 'S-1-5-32-544' | Where-Object { $_.Name -like '*\%s' }) -ne $null`, o.User))
	if err != nil {
		return "", false, fmt.Errorf("could not read the Administrators group: %w", err)
	}
	isAdmin = strings.EqualFold(strings.TrimSpace(out), "True")
	if !isAdmin && o.UserProfile != "" { // the profile folder is not always named after the user
		return filepath.Join(o.UserProfile, ".ssh", "authorized_keys"), false, nil
	}
	return AuthorizedKeysPath(isAdmin, o.ProgramData, o.User), isAdmin, nil
}

// restrictKeys leaves file, an authorized_keys, to SYSTEM and to the user it is for (or the Administrators group). It goes after
// every write: the file is replaced whole, and the new one has its folder's permissions.
func restrictKeys(ctx context.Context, sys System, file, user string, isAdmin bool) error {
	owner := user
	if isAdmin {
		owner = "*S-1-5-32-544"
	}
	if _, err := sys.Run(ctx, "icacls", file, "/inheritance:r", "/grant", "SYSTEM:F", "/grant", owner+":F"); err != nil {
		return fmt.Errorf("permissions of %s: %w", file, err)
	}
	return nil
}

// checkEdge refuses an edge whose name already belongs to another key: the old key would stay authorized without a name.
func checkEdge(c *config.Config, name, fingerprint string) error {
	for _, e := range c.Edges {
		if name != "" && strings.EqualFold(e.Name, name) && e.Key != fingerprint {
			return fmt.Errorf("%s is already registered with another key; if that machine changed its key, remove the old one first: gitsi setup hub rm %s", e.Name, e.Name)
		}
	}
	return nil
}

// recordEdge notes who the key and the addresses belong to. The same key again updates its entry.
func recordEdge(c *config.Config, name, fingerprint string, addresses []string) {
	for i, e := range c.Edges {
		if e.Key == fingerprint {
			c.Edges[i].Addresses = union(e.Addresses, addresses...)
			if name != "" {
				c.Edges[i].Name = name
			}
			return
		}
	}
	if name == "" {
		name = addresses[0]
	}
	c.Edges = append(c.Edges, config.Edge{Name: name, Addresses: addresses, Key: fingerprint})
}

// edgeRow is one admitted edge as `setup hub ls` shows it.
type edgeRow struct {
	Name      string   `json:"name"`
	Addresses []string `json:"addresses"`
	Key       string   `json:"key"`
	LastSeen  string   `json:"last_seen,omitempty"`
	Missing   bool     `json:"key_missing,omitempty"` // registered, but its key is no longer in authorized_keys
}

// hubEdges joins the registered edges with the keys of authorized_keys; a key nobody registered shows with its comment as name.
func hubEdges(edges []config.Edge, authorized string, readable bool) []edgeRow {
	comments, order := map[string]string{}, []string{}
	for _, l := range strings.Split(authorized, "\n") {
		if fp, err := Fingerprint(l); err == nil && !strings.HasPrefix(strings.TrimSpace(l), "#") {
			f := strings.Fields(l)
			if _, seen := comments[fp]; !seen {
				order = append(order, fp)
			}
			comments[fp] = f[len(f)-1]
		}
	}
	var rows []edgeRow
	for _, e := range edges {
		_, found := comments[e.Key]
		rows = append(rows, edgeRow{Name: e.Name, Addresses: e.Addresses, Key: e.Key, Missing: readable && !found})
		delete(comments, e.Key)
	}
	for _, fp := range order {
		if c, left := comments[fp]; left {
			rows = append(rows, edgeRow{Name: c, Key: fp})
		}
	}
	return rows
}

// findEdge picks the row arg names, by name or by the fingerprint of its key.
func findEdge(rows []edgeRow, arg string) (edgeRow, error) {
	var found []edgeRow
	for _, r := range rows {
		if strings.EqualFold(r.Name, arg) || r.Key == NormalizeFingerprint(arg) {
			found = append(found, r)
		}
	}
	switch len(found) {
	case 0:
		return edgeRow{}, fmt.Errorf("no edge called %q; see them with: gitsi setup hub ls", arg)
	case 1:
		return found[0], nil
	}
	return edgeRow{}, fmt.Errorf("%d keys are called %q: give the fingerprint that 'gitsi setup hub ls' shows", len(found), arg)
}

// withoutKey drops from an authorized_keys text the lines with that key.
func withoutKey(text, fingerprint string) string {
	var kept []string
	for _, l := range strings.SplitAfter(text, "\n") {
		if fp, err := Fingerprint(l); err == nil && fp == fingerprint {
			continue
		}
		kept = append(kept, l)
	}
	return strings.Join(kept, "")
}

// hubUserOptions are the options that locate the keys of user.
func hubUserOptions(user string) HubOptions {
	o := HubOptions{User: user, ProgramData: os.Getenv("ProgramData")}
	if o.ProgramData == "" {
		o.ProgramData = `C:\ProgramData`
	}
	// When the allowed user is the one running this, their real profile is the one Windows already knows (not guessed from the name).
	if strings.EqualFold(user, os.Getenv("USERNAME")) {
		if h, err := os.UserHomeDir(); err == nil {
			o.UserProfile = h
		}
	}
	return o
}

// admittedUser is the only user sshd admits on this hub, the one the last `setup hub` wrote in sshd_config: an administrator may
// run gitsi for another user. Without a value setup hub would write, it is the user running this.
func admittedUser(sys System, programData string) (string, error) {
	b, err := sys.ReadFile(filepath.Join(programData, "ssh", "sshd_config"))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	for line := range strings.Lines(string(b)) {
		if matchLine.MatchString(line) {
			break // what follows is not global
		}
		if f := strings.Fields(line); len(f) == 2 && strings.EqualFold(f[0], "AllowUsers") && safe.Name("user", f[1]) == nil {
			return f[1], nil
		}
	}
	return os.Getenv("USERNAME"), nil
}

// preparedByGitsi says whether this machine's sshd has gitsi's block: it may admit edges, whatever its role is now.
func preparedByGitsi(sys System) bool {
	b, err := sys.ReadFile(filepath.Join(hubUserOptions("").ProgramData, "ssh", "sshd_config"))
	port, _ := managedLogin(string(b))
	return err == nil && port != 0
}

// hubEdgesCmd is `setup hub ls` and `setup hub rm <name>`.
func hubEdgesCmd(ctx context.Context, env *module.Env, args []string) error {
	return hubEdgesWith(ctx, env, args, runtime.GOOS, IsAdmin, realSystem{out: env.Stdout})
}

func hubEdgesWith(ctx context.Context, env *module.Env, args []string, platform string, isAdmin func() bool, sys System) error {
	if platform != "windows" {
		return errors.New("setup hub ls and rm are only available on a Windows hub: elsewhere, edit ~/.ssh/authorized_keys and the firewall")
	}
	if env.Config.Role != config.RoleHub && env.Config.Reserve.Host == "" && len(env.Config.Edges) == 0 && !preparedByGitsi(sys) { // one that was a hub still admits them
		return errors.New("this machine is not a hub: run it on the hub")
	}
	if (args[0] == "ls" && len(args) != 1) || (args[0] == "rm" && len(args) != 2) {
		return errors.New("usage: gitsi setup hub ls | gitsi setup hub rm <name>")
	}
	if args[0] == "rm" && !isAdmin() {
		return errors.New("setup hub rm needs administrator rights: open PowerShell as Administrator")
	}
	user, err := admittedUser(sys, hubUserOptions("").ProgramData)
	if err != nil {
		return fmt.Errorf("could not read which user sshd admits: %w", err)
	}
	if isAdmin() {
		me := self(env)
		profile, err := actAs(ctx, env, sys, user) // without that account's profile, what this one has recorded
		switch {
		case err != nil || profile == "":
		case me.cfg.Reserve.Host != "" && env.Config.Role != config.RoleHub: // a reserve is recorded where it was prepared
			if err := me.use(env); err != nil {
				return err
			}
		case args[0] == "rm":
			if err := adopt(env, me, false); err != nil {
				return err
			}
		}
	}
	file, userIsAdmin, err := authorizedKeysFile(ctx, sys, hubUserOptions(user))
	if err != nil {
		return err
	}
	b, rerr := sys.ReadFile(file)
	if errors.Is(rerr, fs.ErrNotExist) {
		rerr = nil
	}
	rows := hubEdges(env.Config.Edges, string(b), rerr == nil)
	if args[0] == "ls" {
		return listHubEdges(env, rows, rerr)
	}
	if rerr != nil {
		return fmt.Errorf("could not read the authorized keys %s: %w", file, rerr)
	}
	restrict := func() error { return restrictKeys(ctx, sys, file, user, userIsAdmin) }
	return removeHubEdge(ctx, env, sys, rows, args[1], file, string(b), restrict)
}

func listHubEdges(env *module.Env, rows []edgeRow, unreadable error) error {
	home, _ := os.UserHomeDir()
	seen, _ := watch.Edges(filepath.FromSlash(path.Join(layout.ForHub(env.Config, home).Home, "watch")), time.Now(), time.Hour)
	for i, r := range rows {
		for _, s := range seen {
			if strings.EqualFold(r.Name, s.User+"@"+s.Edge) {
				rows[i].LastSeen = s.LastPing.Format("2006-01-02 15:04")
			}
		}
	}
	if env.JSON {
		return env.PrintJSON(append([]edgeRow{}, rows...))
	}
	if len(rows) == 0 && unreadable == nil {
		fmt.Fprintln(env.Stdout, "No edge is admitted yet. On the edge: gitsi setup edge -host <hub-ip> -user <user-on-the-hub>")
		return nil
	}
	w := tabwriter.NewWriter(env.Stdout, 0, 0, 2, ' ', 0)
	if len(rows) > 0 {
		fmt.Fprintln(w, "EDGE\tADDRESSES\tKEY\tLAST WATCH")
	}
	dash := func(s string) string {
		if s == "" {
			return "-"
		}
		return s
	}
	for _, r := range rows {
		key := r.Key
		if r.Missing {
			key += " (no longer authorized)"
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", r.Name, dash(strings.Join(r.Addresses, ", ")), key, dash(r.LastSeen))
	}
	if err := w.Flush(); err != nil {
		return err
	}
	if unreadable != nil {
		fmt.Fprintln(env.Stdout, "The keys registered without a name are not shown: run this as Administrator to see them.")
	}
	return nil
}

// unregister takes the machine of a removed row out of the register, and says whether it was there and whether it was a reserve. One
// admitted with another key too stays as it is (again), and one whose key was missing may go on with another, so it only stops being
// a reserve.
func unregister(reg machines.Register, row edgeRow, rows []edgeRow, again bool) (found, reserve bool, err error) {
	list, err := reg.List()
	if err != nil {
		return false, false, err
	}
	m, found := machines.Find(list, row.Name)
	if !found && ident.Valid(row.Name) { // its own name: whoever else had its address is another machine
		return false, false, nil
	}
	if !found { // registered without a name: a reserve is also known by its address
		i := slices.IndexFunc(list, func(m machines.Machine) bool {
			return slices.Contains(row.Addresses, m.Reserve.Host) && !slices.ContainsFunc(rows, func(o edgeRow) bool {
				return o.Key != row.Key && !o.Missing && strings.EqualFold(reg.Name(o.Name), m.Name)
			})
		})
		if i < 0 {
			return false, false, nil
		}
		m = list[i]
	}
	if again {
		return true, false, nil
	}
	if reserve = m.Reserve != (machines.Reserve{}); !row.Missing {
		return true, reserve, reg.Forget(m.Name)
	}
	if reserve {
		err = reg.SetReserve(m, machines.Reserve{})
	}
	return true, reserve, err
}

// removeHubEdge takes away an edge's key first (it is what lets it in), then its addresses, unless another edge uses them or may
// use them: nobody knows the addresses of one registered without a name, and an address without a key lets nobody in.
func removeHubEdge(ctx context.Context, env *module.Env, sys System, rows []edgeRow, arg, file, authorized string, restrict func() error) error {
	reg := machines.Of(env.Config)
	row, err := findEdge(rows, arg)
	if err != nil { // an alias, or the name of now for an edge admitted under an earlier one
		i := slices.IndexFunc(rows, func(r edgeRow) bool { return strings.EqualFold(reg.Name(r.Name), reg.Name(arg)) })
		if i >= 0 {
			row, err = findEdge(rows, rows[i].Name)
		} else if list, lerr := reg.Reserves(""); lerr == nil && env.Config.Role == config.RoleHub { // its key is here under no name, or gone
			if m, ok := machines.Find(list, arg); ok {
				if err := reg.SetReserve(m, machines.Reserve{}); err != nil {
					return err
				}
				fmt.Fprintf(env.Stdout, "%s was a reserve: it gets no more copies of this hub. No key here has its name; see the ones that log in with: gitsi setup hub ls\n", m.Label())
				return nil
			}
		}
	}
	if err != nil {
		return err
	}
	admitted, err := admittedAddresses(ctx, sys)
	if err != nil {
		return err
	}
	var open error // reported at the end: the edge is removed whole anyway
	if !row.Missing {
		if err := sys.WriteFile(file, []byte(withoutKey(authorized, row.Key))); err != nil {
			return err
		}
		open = restrict()
	}
	unnamed := slices.ContainsFunc(rows, func(o edgeRow) bool { return o.Key != row.Key && len(o.Addresses) == 0 })
	keep := slices.DeleteFunc(slices.Clone(admitted), func(a string) bool {
		return !unnamed && slices.Contains(row.Addresses, a) && !slices.ContainsFunc(rows, func(o edgeRow) bool {
			return o.Key != row.Key && slices.Contains(o.Addresses, a)
		})
	})
	if len(keep) != len(admitted) {
		port, err := sys.PowerShell(ctx, winps.SSHRulePort)
		if err != nil {
			return fmt.Errorf("its key was removed, but the firewall could not be read: %w", err)
		}
		n := 0
		if _, err := fmt.Sscan(port, &n); err != nil || n < 1 || n > 65535 {
			return fmt.Errorf("its key was removed, but the port of the gitsi-ssh rule is not a number: %q", strings.TrimSpace(port))
		}
		if _, err := sys.PowerShell(ctx, admitScript(n, keep)); err != nil {
			return fmt.Errorf("its key was removed, but not its address: %w", err)
		}
	}
	again := slices.ContainsFunc(rows, func(o edgeRow) bool { // admitted with another key too, maybe under an earlier name
		return o.Key != row.Key && !o.Missing && strings.EqualFold(reg.Name(o.Name), reg.Name(row.Name))
	})
	// before it leaves the configuration: when this fails, the same command finds it again
	found, reserve, err := unregister(reg, row, rows, again)
	if err != nil {
		return fmt.Errorf("%s is still in the register of machines, and if it is a reserve it gets copies of what this hub holds, private values included; run this again: %w", row.Name, err)
	}
	err = env.Config.Update(func(c *config.Config) error {
		c.Edges = slices.DeleteFunc(c.Edges, func(e config.Edge) bool { return e.Key == row.Key })
		return nil
	})
	if err != nil {
		return err
	}
	if row.Missing {
		fmt.Fprintf(env.Stdout, "%s removed, but its key was not in %s: it may have changed it with 'gitsi setup key'. Look for it in 'gitsi setup hub ls' and remove it by its fingerprint.\n", row.Name, file)
	} else {
		fmt.Fprintf(env.Stdout, "%s removed: its key no longer logs in. A session it has open lasts until it closes.\n", row.Name)
	}
	if reserve {
		fmt.Fprintf(env.Stdout, "%s was a reserve: it gets no more copies of this hub. To make it one again, there: gitsi setup hub -reserve\n", row.Name)
	}
	if reserves, err := reg.Reserves(""); err == nil && env.Config.Role == config.RoleHub {
		for _, m := range reserves {
			if !found {
				fmt.Fprintf(env.Stdout, "Which machine had that key is not known. If it was %s, it still gets a copy of all this hub holds, private values included. To stop it: gitsi setup hub rm %s\n", m.Label(), m.Name)
			}
			fmt.Fprintf(env.Stdout, "It still logs in to %s, which may become the hub. To remove it there too, on that machine as Administrator: gitsi setup hub -reserve\n", m.Label())
		}
	}
	if len(row.Addresses) == 0 {
		fmt.Fprintf(env.Stdout, "Its address is not known, so the firewall still admits: %s\n", strings.Join(admitted, ", "))
	} else if unnamed {
		fmt.Fprintf(env.Stdout, "The firewall still admits %s: an edge registered without a name may use it. Give them one by running 'gitsi setup hub' with -edge and their key.\n", strings.Join(row.Addresses, ", "))
	} else if len(keep) == 0 {
		fmt.Fprintln(env.Stdout, "The firewall admits no machine now.")
	}
	return open
}

// warnOpenRules tells about the rules of others that open the same port: they let in machines gitsi's rule does not. They are not
// gitsi's, so it only gives the command.
func warnOpenRules(ctx context.Context, env *module.Env, sys System) {
	out, err := sys.PowerShell(ctx, winps.OtherSSHRules)
	if err != nil {
		fmt.Fprintf(env.Stdout, "Warning: could not check whether other firewall rules open the port: %v\n", err)
		return
	}
	for _, name := range strings.Split(strings.ReplaceAll(out, "\r", ""), "\n") {
		if name = strings.TrimSpace(name); name != "" {
			fmt.Fprintf(env.Stdout, "Warning: another firewall rule, '%s', also opens this port and may admit any machine. To close it:\n  Disable-NetFirewallRule -Name %s\n",
				name, winps.Quote(name))
		}
	}
}
