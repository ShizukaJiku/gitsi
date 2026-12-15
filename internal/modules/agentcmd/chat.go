package agentcmd

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strings"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/fault"
	"github.com/ShizukaJiku/gitsi/internal/gateway"
	"github.com/ShizukaJiku/gitsi/internal/module"
	"github.com/ShizukaJiku/gitsi/internal/policy"
)

// catalog names what each known agent needs, so that its user does not have to find it out. No host is in two entries: removing one
// agent leaves the others whole.
var catalog = map[string][]string{
	"claude": {"api.anthropic.com", "mcp-proxy.anthropic.com", "claude.ai", "claude.com", "platform.claude.com", "downloads.claude.ai", "code.claude.com"},
	"codex":  {"chatgpt.com", "ab.chatgpt.com", "auth.openai.com", "api.openai.com", "developers.openai.com"},
}

func chatCmd(ctx context.Context, env *module.Env, args []string) error {
	fs := module.NewFlagSet("agent chat", env.Stderr)
	// everything after the command is the agent's
	if err := fs.Parse(args); err != nil {
		return err
	}
	rest := fs.Args()
	if len(rest) == 0 {
		return errors.New("usage: gitsi agent chat -- <program> [args...]")
	}
	program, err := exec.LookPath(rest[0])
	if err != nil {
		return err
	}
	// Ctrl+C belongs to the agent, which gets it from the terminal: here it ends nothing
	ctx = context.WithoutCancel(ctx)
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	out := &gateway.Egress{
		Allowed: func() error { return allowed(policy.Egress) },
		Connect: func(ctx context.Context) (*gateway.Link, []string, error) {
			link, answer, err := connect(ctx, env, modeEgress, gateway.EgressCapability, cwd)
			if err == nil && len(answer.Hosts) == 0 {
				_ = link.Serve(ctx, nil) // the hub has already ended it
				return nil, nil, fault.New(fault.NotConfigured, "the hub does not list any host for an agent", "on the hub: gitsi agent host add claude")
			}
			return link, answer.Hosts, err
		},
	}
	address, stop, err := out.Start(ctx)
	if err != nil {
		return err
	}
	defer stop()
	if before := proxyInUse(); before != "" {
		// shortcut: what goes out from here does not use that proxy; chain it if someone needs both
		fmt.Fprintf(env.Stderr, "agent chat: %s was already set; the agent uses gitsi's proxy instead, and what goes out from here does not pass through yours\n", before)
	}

	cmd := exec.Command(program, rest[1:]...)
	cmd.Env = append(os.Environ(), proxyEnv(address)...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = env.Stdin, env.Stdout, env.Stderr
	_ = policy.Audit(env.Config.Policy, "agent.chat", "program="+rest[0])
	err = cmd.Run()

	direct, hub := out.Failures()
	if len(direct) > 0 {
		fmt.Fprintf(env.Stderr, "agent chat: this machine could not reach %s\n  if the agent needs them, the hub can reach them instead; on the hub: gitsi agent host add %s\n",
			strings.Join(direct, ", "), strings.Join(direct, " "))
	}
	if hub != nil {
		fmt.Fprintln(env.Stderr, "agent chat: the last failure through the hub:", hub)
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return &module.ExitError{Code: exit.ExitCode()}
	}
	return err
}

// proxyInUse is the proxy variable the user already had, "" when none.
func proxyInUse() string {
	for _, name := range []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy"} {
		if os.Getenv(name) != "" {
			return name
		}
	}
	return ""
}

// proxyEnv sends a program and its children through the proxy at address, except what they ask of this machine.
func proxyEnv(address string) []string {
	own := "localhost,127.0.0.1,::1"
	for _, name := range []string{"NO_PROXY", "no_proxy"} {
		if v := os.Getenv(name); v != "" {
			own += "," + v
			break
		}
	}
	vars := []string{"HTTPS_PROXY=" + address, "HTTP_PROXY=" + address, "NO_PROXY=" + own}
	if runtime.GOOS != "windows" { // there the names have no case
		vars = append(vars, "https_proxy="+address, "http_proxy="+address, "no_proxy="+own)
	}
	return append(vars, "NODE_USE_ENV_PROXY=1")
}

// egressHosts is the hub's list, read again each time and validated: config.json may be edited by hand.
func egressHosts() ([]string, error) {
	cfg, err := liveConfig()
	if err != nil {
		return nil, err
	}
	hosts := make([]string, 0, len(cfg.Agent.Hosts))
	for _, entry := range cfg.Agent.Hosts {
		host, err := gateway.EgressHost(entry)
		if err != nil {
			return nil, fmt.Errorf("agent.hosts: %w", err)
		}
		hosts = append(hosts, host)
	}
	return hosts, nil
}

const hostUsage = "usage: gitsi agent host add|rm <claude|codex|host|*.domain>...  |  gitsi agent host ls"

func hostCmd(_ context.Context, env *module.Env, args []string) error {
	fs := module.NewFlagSet("agent host", env.Stderr)
	rest, err := module.ParseInterleaved(fs, args)
	if err != nil {
		return err
	}
	if len(rest) == 1 && rest[0] == "ls" {
		hosts, err := egressHosts()
		if err != nil {
			return err
		}
		if env.JSON {
			return env.PrintJSON(hosts)
		}
		if len(hosts) == 0 {
			fmt.Fprintln(env.Stdout, "No host: an agent on an edge cannot go out through this hub. Add one: gitsi agent host add claude")
		}
		for _, h := range hosts {
			fmt.Fprintln(env.Stdout, h)
		}
		return nil
	}
	if len(rest) < 2 || rest[0] != "add" && rest[0] != "rm" {
		return errors.New(hostUsage)
	}
	adding := rest[0] == "add"
	var hosts []string
	for _, name := range rest[1:] {
		if known, ok := catalog[strings.ToLower(name)]; ok {
			hosts = append(hosts, known...)
			continue
		}
		host, err := gateway.EgressHost(name)
		if err != nil && adding {
			return err
		} else if err != nil {
			host = name // an invalid entry written by hand can still be removed
		}
		hosts = append(hosts, host)
	}
	var changed []string
	if err := env.Config.Update(func(cfg *config.Config) error {
		changed = nil
		for _, h := range hosts {
			if at := slices.Index(cfg.Agent.Hosts, h); adding && at < 0 {
				cfg.Agent.Hosts = append(cfg.Agent.Hosts, h)
				changed = append(changed, h)
			} else if !adding && at >= 0 {
				cfg.Agent.Hosts = slices.Delete(cfg.Agent.Hosts, at, at+1)
				changed = append(changed, h)
			}
		}
		return nil
	}); err != nil {
		return err
	}
	if len(changed) == 0 {
		fmt.Fprintln(env.Stdout, "Nothing to change. See the list: gitsi agent host ls")
		return nil
	}
	_ = policy.Audit(env.Config.Policy, "agent.host", rest[0]+" "+strings.Join(changed, " "))
	if adding {
		fmt.Fprintf(env.Stdout, "Added: %s\nAn 'agent chat' that is already open sees them when it is started again.\n", strings.Join(changed, ", "))
	} else {
		fmt.Fprintf(env.Stdout, "Removed: %s\n", strings.Join(changed, ", "))
	}
	return nil
}

func completeHost(_ context.Context, env *module.Env, args []string) []string {
	switch {
	case len(args) == 0:
		return []string{"add", "ls", "rm"}
	case args[0] == "add":
		return []string{"claude", "codex"}
	case args[0] == "rm":
		return append([]string{"claude", "codex"}, env.Config.Agent.Hosts...)
	}
	return nil
}
