// Package doctor checks that the environment is ready (tools, VPN, connectivity, login, listening ports).
package doctor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/fault"
	"github.com/ShizukaJiku/gitsi/internal/hubclient"
	"github.com/ShizukaJiku/gitsi/internal/hubssh"
	"github.com/ShizukaJiku/gitsi/internal/layout"
	"github.com/ShizukaJiku/gitsi/internal/module"
	"github.com/ShizukaJiku/gitsi/internal/transport"
	"github.com/ShizukaJiku/gitsi/internal/winps"
)

type mod struct{}

// New returns the module.
func New() module.Module { return mod{} }

func (mod) Name() string { return "doctor" }

func (mod) Commands() []module.Command {
	return []module.Command{
		{Name: "check", JSON: true, Summary: "Diagnose without changing anything; --active tests send and run", Roles: module.Both, Run: check, Flags: []string{"-active", "-out"}},
	}
}

// report prints the results and returns an error when any is FAIL.
func report(w io.Writer, rs []Result, m Mode) error {
	var pass, info, warn, fail int
	for _, r := range rs {
		if !m.JSON && !(m.Quiet && (r.Level == Pass || r.Level == Info)) { // -q: warnings and failures only
			fmt.Fprintf(w, "[%s] %-26s %s\n", r.Level, r.Name, r.Detail)
		}
		switch r.Level {
		case Pass:
			pass++
		case Info:
			info++
		case Warn:
			warn++
		case Fail:
			fail++
		}
	}
	if m.JSON {
		if err := writeJSON(w, rs, pass, info, warn, fail); err != nil {
			return err
		}
	} else {
		fmt.Fprintf(w, "\nSummary: %d OK, %d warnings, %d failures\n", pass, warn, fail)
	}
	if fail > 0 {
		return errors.New("some checks failed")
	}
	return nil
}

// EdgeChecks diagnoses the edge: tools, configuration, VPN, connectivity, login, hub and ports.
func EdgeChecks(ctx context.Context, cfg *config.Config, tr transport.Transport, d Deps, o Options) []Result {
	var rs []Result
	toolChecks(ctx, d, &rs, "ssh", "git", "scp")

	h := cfg.Hub
	if h.Host == "" || h.User == "" {
		add(&rs, Fail, "configuration", "the hub is missing: run 'gitsi setup edge -host <hub-ip> -user <user>'")
		return rs
	}
	if err := h.Validate(); err != nil {
		add(&rs, Fail, "configuration", "%v: fix it with 'gitsi config set <key> <value>'", err)
		return rs
	}
	add(&rs, Pass, "configuration", "%s@%s", h.User, h.Host)
	if h.KeyFile != "" {
		if d.FileExists(h.KeyFile) {
			add(&rs, Pass, "SSH key", "%s", h.KeyFile)
			keyFingerprint(ctx, d, h.KeyFile, &rs)
		} else {
			add(&rs, Fail, "SSH key", "%s does not exist", h.KeyFile)
		}
	}

	reserve := cfg.Reserve.Host != "" && transport.IsWindows(hostOS)
	if reserve { // before the hub: it matters the day that one does not answer
		reserveChecks(ctx, d, cfg.Reserve, &rs)
	}
	listeners := func() {
		if !transport.IsWindows(hostOS) { // they are read from Windows' netstat
			add(&rs, Info, "listening ports", "not checked on Linux and macOS")
			return
		}
		if reserve {
			listenerChecks(ctx, d, &rs, servicePorts(cfg), true, sshdPIDs(powerShell(ctx, d))...)
			return
		}
		listenerChecks(ctx, d, &rs, servicePorts(cfg), false)
	}

	vpnCheck(ctx, d, &rs)
	if o.SSHConfig {
		sshOptions(ctx, d, h, &rs)
	}

	port := h.Port
	if port == 0 {
		port = 22
	}
	addr := net.JoinHostPort(h.Host, strconv.Itoa(port))
	switch err := d.Dial(addr, 4*time.Second); {
	case err != nil && h.Tunneled():
		// away from the hub's network its address does not answer, and that is what the tunnel is for (D48)
		add(&rs, Info, "TCP to the hub", "%s does not answer from this network: the tunnel (%s) carries the connection", addr, h.TunnelHost)
	case err != nil:
		add(&rs, Fail, "TCP to the hub", "%s does not answer: %v (is the network, a VPN or the hub's firewall blocking it?)", addr, err)
		listeners()
		return rs
	default:
		add(&rs, Pass, "TCP to the hub", "%s reachable", addr)
	}

	if tr == nil {
		add(&rs, Fail, "transport", "no SSH transport configured")
		return rs
	}
	if err := transport.Login(ctx, tr); err != nil {
		add(&rs, Fail, "SSH login", "%s", fault.Line(err))
		return rs
	}
	via := ""
	if transport.Tunneling(tr) {
		via = " through the tunnel (" + h.TunnelHost + ")"
	}
	add(&rs, Pass, "SSH login", "key authentication works%s", via)
	tunnelRoute(ctx, d, h, via != "", &rs)

	// The folder layout is decided by the hub: it is asked (never configured on the edge).
	lay, lerr := resolveLayout(ctx, cfg, o)
	switch {
	case lerr == nil:
		add(&rs, Pass, "hub layout", "repos: %s | mailbox: %s | gitsi: %s", lay.Repos, lay.Mailbox, lay.Binary)
	default:
		add(&rs, Warn, "hub layout", "could not be learned: %s", fault.Line(lerr))
	}

	probe, prefix, shell := windowsProbe(lay, lerr), "ps=", "PowerShell"
	if !transport.IsWindows(h.OS) {
		probe, prefix, shell = unixProbe(lay, lerr), "sh=", "POSIX shell on"
	}
	res, err := tr.Run(ctx, probe)
	out := strings.TrimSpace(res.Stdout)
	switch {
	case err == nil && strings.HasPrefix(out, prefix):
		add(&rs, Pass, "hub shell", "%s %s", shell, field(out, strings.TrimSuffix(prefix, "=")))
		if field(out, "git") == "True" {
			add(&rs, Pass, "git on the hub", "installed")
		} else {
			add(&rs, Fail, "git on the hub", "not on the SSH session's PATH")
		}
		if lerr == nil {
			if field(out, "repos") == "True" {
				add(&rs, Pass, "repos folder", "%s exists", lay.Repos)
			} else {
				add(&rs, Info, "repos folder", "%s does not exist yet (the hub creates it with the first 'share')", lay.Repos)
			}
		}
	case transport.IsWindows(h.OS):
		add(&rs, Fail, "hub shell", "it does not look like PowerShell (Git will fail on the quotes); run 'gitsi setup hub' on the hub")
	default:
		add(&rs, Fail, "hub shell", "no answer from a POSIX shell (exit code %d): %s", res.ExitCode, strings.TrimSpace(res.Stderr))
	}

	listeners()
	policyChecks(cfg, &rs)

	if o.Tunnel {
		tunnelCheck(ctx, d, tr, port, &rs)
	}
	if o.Serve {
		serveCheck(ctx, cfg, tr, &rs)
	}
	return rs
}

// tunnelRoute tries the hub's tunnel while its address answers: it is the way away from home, and a wrong command or an
// expired access should show up while the user is still on the hub's network to fix it (D48).
func tunnelRoute(ctx context.Context, d Deps, h config.Hub, tunneling bool, rs *[]Result) {
	switch {
	case !h.Tunneled():
		return
	case tunneling:
		add(rs, Pass, "tunnel", "%s carries the connection now", h.TunnelHost)
		return
	case d.ThroughTunnel == nil:
		return
	}
	start := time.Now()
	if err := transport.Login(ctx, d.ThroughTunnel(h)); err != nil {
		add(rs, Warn, "tunnel", "%s", fault.Line(err)) // a failure through the tunnel names it (transport)
		return
	}
	add(rs, Pass, "tunnel", "%s also reaches the hub (%.1f s), for when this network does not", h.TunnelHost, time.Since(start).Seconds())
}

// hostOS is this machine's OS. A variable for tests.
var hostOS = runtime.GOOS

// windowsProbe and unixProbe ask the hub's shell, in one line, for its version, whether git is there and whether the repos
// folder exists. The layout's paths hold no quote (layout.Check).
func windowsProbe(lay layout.Layout, lerr error) string {
	repos := "'?'"
	if lerr == nil {
		repos = "$(Test-Path '" + lay.Repos + "')"
	}
	return `"ps=$($PSVersionTable.PSVersion.ToString()) git=$([bool](Get-Command git -ErrorAction SilentlyContinue)) repos=` + repos + `"`
}

func unixProbe(lay layout.Layout, lerr error) string {
	repos := "'?'"
	if lerr == nil {
		repos = "$([ -d '" + lay.Repos + "' ] && echo True || echo False)"
	}
	return `echo "sh=$(uname -s) git=$(command -v git >/dev/null 2>&1 && echo True || echo False) repos=` + repos + `"`
}

// keyFingerprint shows the public fingerprint of the key this machine presents: the one the hub's authorized_keys must hold
// when the login is rejected. Only the public part is read.
func keyFingerprint(ctx context.Context, d Deps, key string, rs *[]Result) {
	pub := key + ".pub"
	if !d.FileExists(pub) {
		return
	}
	out, err := d.Output(ctx, "ssh-keygen", "-lf", pub)
	if fp := strings.Fields(out); err == nil && len(fp) >= 2 {
		add(rs, Info, "SSH key fingerprint", "%s (the hub's authorized_keys must have this key)", fp[1])
	}
}

// sshShown are the options of ssh -G that change how the hub is reached or who logs in.
var sshShown = []string{"hostname", "user", "port", "identityfile", "proxycommand", "proxyjump", "controlmaster", "connecttimeout",
	"stricthostkeychecking", "userknownhostsfile"}

// sshOptions shows what OpenSSH will really apply to the hub (ssh -G evaluates ~/.ssh/config without connecting).
func sshOptions(ctx context.Context, d Deps, h config.Hub, rs *[]Result) {
	// the same options gitsi's own runs pass (key, BatchMode, timeout...), or -G would describe an ssh gitsi never runs
	ssh := hubssh.New(h)
	out, err := d.Output(ctx, "ssh", ssh.ConfigArgs()...)
	if err != nil {
		add(rs, Warn, "SSH options", "ssh -G failed: %v", err)
		return
	}
	var kept []string
	for _, line := range strings.Split(strings.ReplaceAll(out, "\r", ""), "\n") {
		k, _, _ := strings.Cut(line, " ")
		if slices.Contains(sshShown, strings.ToLower(k)) { // Windows' OpenSSH prints "User" capitalized
			kept = append(kept, line)
		}
	}
	add(rs, Info, "SSH options", "%s", strings.Join(kept, " | "))
}

// LayoutFunc returns the hub's layout (normally env.HubLayout).
type LayoutFunc func(ctx context.Context) (layout.Layout, error)

// resolveLayout gets the hub's layout with the given function (the hub announces it).
func resolveLayout(ctx context.Context, cfg *config.Config, o Options) (layout.Layout, error) {
	if o.Layout != nil {
		return o.Layout(ctx)
	}
	return layout.Layout{}, fault.New(fault.NotConfigured, "there is no way to learn the hub's layout", "")
}

func field(s, key string) string {
	for _, f := range strings.Fields(s) {
		if strings.HasPrefix(f, key+"=") {
			return strings.TrimPrefix(f, key+"=")
		}
	}
	return ""
}

func servicePorts(cfg *config.Config) []int {
	var p []int
	for _, s := range cfg.Services {
		p = append(p, s.LocalPort)
	}
	return p
}

func policyChecks(cfg *config.Config, rs *[]Result) {
	p := cfg.Policy
	var on []string
	for name, v := range map[string]bool{"send": p.AllowSend, "take": p.AllowTake, "services": p.AllowServices, "exec": p.AllowExec, "clip": p.AllowClip, "gateway": p.AllowGateway, "agentexec": p.AllowAgentExec, "egress": p.AllowEgress} {
		if v {
			on = append(on, name)
		}
	}
	if len(on) == 0 {
		add(rs, Pass, "optional features", "all off (Git only)")
		return
	}
	slices.Sort(on)
	add(rs, Info, "optional features", "enabled: %s", strings.Join(on, ", "))
}

// tunnelCheck opens a temporary -L to the hub's sshd, checks that 127.0.0.1 answers and closes it.
func tunnelCheck(ctx context.Context, d Deps, tr transport.Transport, hubPort int, rs *[]Result) {
	lp, err := freePort()
	if err != nil {
		add(rs, Fail, "-L tunnel", "no free local port: %v", err)
		return
	}
	tctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	t, err := tr.Forward(tctx, []transport.Forward{{LocalPort: lp, RemotePort: hubPort}})
	if err != nil {
		add(rs, Fail, "-L tunnel", "could not open: %v", err)
		return
	}
	defer t.Close()
	local := net.JoinHostPort("127.0.0.1", strconv.Itoa(lp))
	for end := time.Now().Add(8 * time.Second); time.Now().Before(end); time.Sleep(300 * time.Millisecond) {
		if d.Dial(local, time.Second) == nil {
			add(rs, Pass, "-L tunnel", "127.0.0.1:%d -> hub's sshd works (tunnel closed)", lp)
			return
		}
	}
	add(rs, Fail, "-L tunnel", "the tunnel did not answer in 8 s (AllowTcpForwarding on the hub or a network rule)")
}

// HubChecks diagnoses the hub: tools, sshd, firewall, repos and exposed ports.
func HubChecks(ctx context.Context, cfg *config.Config, d Deps) []Result {
	var rs []Result
	toolChecks(ctx, d, &rs, "git", "ssh")

	ps := powerShell(ctx, d)
	windows := transport.IsWindows(hostOS)
	if windows {
		windowsSSHChecks(ps, "gitsi setup hub", &rs)
	} else {
		add(&rs, Info, "sshd and firewall", "not checked on Linux and macOS: they are configured outside gitsi")
	}
	home, _ := os.UserHomeDir()
	lay := layout.ForHub(cfg, home) // the hub decides its layout (config.home / config.repos_dir, with defaults)
	add(&rs, Info, "layout", "home: %s | repos: %s | mailbox: %s", lay.Home, lay.Repos, lay.Mailbox)
	if err := lay.Check(); err != nil {
		// the edges would reject this layout (it ends up in PowerShell commands): say it here, with the way out
		add(&rs, Fail, "layout paths", "%v: edges cannot use it; %s", err, layout.FixHint)
	}
	if d.FileExists(filepath.FromSlash(lay.Repos)) {
		add(&rs, Pass, "repos folder", "%s", lay.Repos)
	} else {
		add(&rs, Info, "repos folder", "%s does not exist yet (created with the first 'share')", lay.Repos)
	}
	if d.FileExists(filepath.FromSlash(lay.Binary)) {
		add(&rs, Pass, "published gitsi", "%s (what the edges download with 'gitsi update')", lay.Binary)
	} else {
		add(&rs, Warn, "published gitsi", "no binary at %s: run 'gitsi update -publish'", lay.Binary)
	}
	if !windows {
		return rs // the listening ports are read from Windows' netstat
	}
	listenerChecks(ctx, d, &rs, nil, true, sshdPIDs(ps)...)
	return rs
}

func powerShell(ctx context.Context, d Deps) func(string) string {
	return func(script string) string {
		out, _ := d.Output(ctx, "powershell", "-NoProfile", "-NonInteractive", "-Command", script)
		return strings.TrimSpace(out)
	}
}

func sshdPIDs(ps func(string) string) (pids []string) {
	for _, f := range strings.Fields(ps("(Get-Process sshd -ErrorAction SilentlyContinue).Id")) {
		if _, err := strconv.Atoi(f); err == nil {
			pids = append(pids, f)
		}
	}
	return pids
}

// reserveChecks looks at what lets this edge become the hub and be entered from the other machines.
func reserveChecks(ctx context.Context, d Deps, r config.Reserve, rs *[]Result) {
	const setup = "gitsi setup hub -reserve"
	ps := powerShell(ctx, d)
	windowsSSHChecks(ps, setup, rs)
	if net.ParseIP(r.Host) != nil && ps("[bool](Get-NetIPAddress -IPAddress '"+r.Host+"' -ErrorAction SilentlyContinue)") != "True" {
		add(rs, Fail, "reserve address", "this machine no longer has %s, where the others look for it; as Administrator: %s", r.Host, setup)
		return
	}
	add(rs, Pass, "reserve address", "%s", r.Host)
}

// windowsSSHChecks looks at the sshd service and the firewall rule that setup, the command, leaves.
func windowsSSHChecks(ps func(string) string, setup string, rs *[]Result) {
	if st := ps("(Get-Service sshd -ErrorAction SilentlyContinue).Status"); st == "Running" {
		add(rs, Pass, "sshd service", "running")
	} else {
		add(rs, Fail, "sshd service", "not running (%q); run '%s'", st, setup)
	}
	if ps("[bool](Get-NetFirewallRule -Name 'gitsi-ssh' -ErrorAction SilentlyContinue)") != "True" {
		add(rs, Warn, "firewall", "the gitsi-ssh rule does not exist; run '%s'", setup)
		return
	}
	add(rs, Pass, "firewall", "gitsi-ssh rule present (only the edges' IPs)")
	for _, name := range strings.Split(ps(winps.OtherSSHRules), "\n") {
		if name = strings.TrimSpace(name); name != "" {
			add(rs, Warn, "other firewall rule", "'%s' also opens the SSH port and may admit any machine; to close it, as Administrator: Disable-NetFirewallRule -Name %s",
				name, winps.Quote(name))
		}
	}
}

// serveCheck opens a real session with `gitsi serve --stdio` on the hub and reports which launch form worked.
func serveCheck(ctx context.Context, cfg *config.Config, tr transport.Transport, rs *[]Result) {
	c, err := hubclient.Dial(ctx, tr, "drop")
	if err != nil {
		add(rs, Fail, "hub protocol", "%v", err)
		return
	}
	defer c.Close()
	add(rs, Pass, "hub protocol", "%s answers (method %s)", c.Hello.Agent, c.Method)
	if _, err := layout.FromInfo(c.Hello.Info); err != nil {
		add(rs, Warn, "announced layout", "%v (update the hub's gitsi: 'gitsi update -publish')", err)
	}
	if !c.Has("drop") {
		add(rs, Warn, "mailbox", "the hub does not announce the mailbox: on the hub: gitsi update -publish (and, if it was never set up, gitsi setup hub)")
	}
}

// Mode is the output mode of the diagnosis report.
type Mode struct {
	Quiet bool // warnings and failures only
	JSON  bool // a JSON object instead of text
}

type jsonResult struct {
	Level  string `json:"level"` // ok | info | warn | fail
	Name   string `json:"name"`
	Detail string `json:"detail"`
}

type jsonReport struct {
	Results []jsonResult   `json:"results"`
	Summary map[string]int `json:"summary"`
}

func writeJSON(w io.Writer, rs []Result, pass, info, warn, fail int) error {
	rep := jsonReport{Results: []jsonResult{}, Summary: map[string]int{"ok": pass, "info": info, "warn": warn, "fail": fail}}
	for _, r := range rs {
		rep.Results = append(rep.Results, jsonResult{Level: strings.ToLower(strings.TrimSpace(r.Level.String())), Name: r.Name, Detail: r.Detail})
	}
	b, err := json.MarshalIndent(rep, "", "  ")
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(w, string(b))
	return err
}
