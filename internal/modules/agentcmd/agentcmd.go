// Package agentcmd exposes the agent sessions (docs/AGENT.md): `agent open` on the edge lets the hub run commands there, and `agent
// run` and `agent ls` on the hub use the sessions that are open; `agent chat` on the edge runs an agent there that goes out through
// the hub toward the hosts of `agent host`. The logic lives in internal/agentexec and internal/gateway (Egress); this wires it to
// ssh, the config and the CLI.
package agentcmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"sync"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/agentexec"
	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/fault"
	"github.com/ShizukaJiku/gitsi/internal/gateway"
	"github.com/ShizukaJiku/gitsi/internal/hub"
	"github.com/ShizukaJiku/gitsi/internal/hubclient"
	"github.com/ShizukaJiku/gitsi/internal/module"
	"github.com/ShizukaJiku/gitsi/internal/policy"
	"github.com/ShizukaJiku/gitsi/internal/proto"
	"github.com/ShizukaJiku/gitsi/internal/version"
	"github.com/ShizukaJiku/gitsi/internal/watch"
)

type mod struct{}

// New returns the module.
func New() module.Module { return mod{} }

func (mod) Name() string { return "agent" }

func (mod) Commands() []module.Command {
	return []module.Command{
		{Group: "agent", Name: "open", Summary: "Let the hub run commands on this edge while this terminal is open", Roles: module.Edge,
			Feature: policy.AgentExec, NeedsHub: true, Run: openCmd, Flags: []string{"-ask", "-idle"}},
		{Group: "agent", Name: "run", JSON: true, Summary: "Run a command on an edge with an agent session open", Roles: module.Hub,
			Run: runCmd, Flags: []string{"-cwd", "-edge", "-shell", "-timeout"}},
		{Group: "agent", Name: "chat", Summary: "Run an agent here that goes out through the hub", Roles: module.Edge,
			Feature: policy.Egress, NeedsHub: true, Run: chatCmd},
		{Group: "agent", Name: "install", Summary: "Install here the agent the hub has (claude)", Roles: module.Edge,
			Feature: policy.Egress, NeedsHub: true, Run: installCmd,
			Complete: func(context.Context, *module.Env, []string) []string { return installable }},
		{Group: "agent", Name: "host", JSON: true, Summary: "Hosts the hub reaches for an edge's agent: add, ls, rm", Roles: module.Hub,
			Run: hostCmd, Complete: completeHost},
		{Group: "agent", Name: "ls", JSON: true, Summary: "List the edges with an agent session open", Roles: module.Hub, Run: lsCmd},
	}
}

// Session modes.
const (
	modeExec   = "exec"
	modeEgress = "egress"
)

// greeting opens an agent session: what the edge offers and who it is.
type greeting struct {
	Mode    string `json:"mode"`
	Edge    string `json:"edge"`
	OS      string `json:"os"`
	Arch    string `json:"arch"`
	Cwd     string `json:"cwd"`
	Version string `json:"version"`
}

// welcome is the hub's answer; after it, the session is a gateway.Link.
type welcome struct {
	OK    bool     `json:"ok"`
	Hosts []string `json:"hosts,omitempty"` // modeEgress: the hub's list
}

// connect opens an agent session with the hub.
func connect(ctx context.Context, env *module.Env, mode, capability, cwd string) (*gateway.Link, welcome, error) {
	var answer welcome
	c, err := hubclient.Dial(ctx, env.Transport, capability)
	if err != nil {
		return nil, answer, err
	}
	closeWire := sync.OnceFunc(func() { _ = c.Close() })
	if !c.Has(capability) {
		closeWire()
		return nil, answer, fault.New(fault.HubBinary, "the hub's gitsi does not serve agent sessions: it is older than this one", "on the hub: gitsi update -publish")
	}
	late := time.AfterFunc(15*time.Second, closeWire)
	machine, user := watch.LocalIdentity()
	err = proto.WriteJSON(c.RW, proto.KindAgent, greeting{Mode: mode, Edge: user + "@" + machine, OS: runtime.GOOS, Arch: runtime.GOARCH, Cwd: cwd, Version: version.Version})
	if err == nil {
		var f proto.Frame
		if f, err = proto.Expect(c.RW, proto.KindAgent); err == nil {
			err = json.Unmarshal(f.Payload, &answer)
		}
	}
	if !late.Stop() || err == nil && !answer.OK {
		err = errors.Join(err, errors.New("the hub did not open the agent session"))
	}
	if err != nil {
		closeWire()
		return nil, answer, err
	}
	return gateway.NewLink(c.RW, closeWire), answer, nil
}

// handler serves agent sessions inside `gitsi serve --stdio`.
type handler struct {
	dir   string
	audit func(action, detail string)
}

// HubHandler is used by `serve --stdio` on the hub.
func HubHandler(env *module.Env) (hub.Router, []string) {
	dir, err := agentexec.DefaultDir()
	if err != nil || env.Config.Role != config.RoleHub {
		return handler{}, nil
	}
	audit := func(action, detail string) { _ = policy.Audit(env.Config.Policy, action, detail) }
	return handler{dir, audit}, []string{agentexec.Capability, gateway.EgressCapability}
}

func (handler) Handles(k proto.Kind) bool { return k == proto.KindAgent }

func (handler) TakesOver(k proto.Kind) bool { return k == proto.KindAgent }

func (handler) Handle(context.Context, proto.Frame, io.Writer) error {
	return errors.New("an agent session needs its own channel")
}

func (h handler) HandleSession(ctx context.Context, first proto.Frame, in io.Reader, out io.Writer) error {
	var g greeting
	if err := json.Unmarshal(first.Payload, &g); err != nil {
		return errors.New("invalid agent greeting")
	}
	if h.dir == "" {
		return errors.New("this machine is not a hub")
	}
	if g.Mode != modeExec && g.Mode != modeEgress {
		return fmt.Errorf("this hub does not know the agent session mode %q", g.Mode)
	}
	wire := struct {
		io.Reader
		io.Writer
	}{in, out}
	if g.Mode == modeEgress {
		list, err := egressHosts()
		if err != nil {
			return err
		}
		if err := proto.WriteJSON(out, proto.KindAgent, welcome{OK: true, Hosts: list}); err != nil || len(list) == 0 {
			return err
		}
		h.audit("agent.egress", "edge="+g.Edge)
		return gateway.ServeEgress(ctx, gateway.NewLink(wire, nil), egressHosts)
	}
	if err := proto.WriteJSON(out, proto.KindAgent, welcome{OK: true}); err != nil {
		return err
	}
	return agentexec.Serve(ctx, h.dir, agentexec.Session{Edge: g.Edge, OS: g.OS, Arch: g.Arch, Cwd: g.Cwd, Version: g.Version}, gateway.NewLink(wire, nil))
}

func lsCmd(_ context.Context, env *module.Env, args []string) error {
	fs := module.NewFlagSet("agent ls", env.Stderr)
	rest, err := module.ParseInterleaved(fs, args)
	if err != nil {
		return err
	}
	if len(rest) > 0 {
		return errors.New("usage: gitsi agent ls")
	}
	dir, err := agentexec.DefaultDir()
	if err != nil {
		return err
	}
	list, err := agentexec.List(dir)
	if err != nil {
		return err
	}
	if env.JSON {
		return env.PrintJSON(list)
	}
	if len(list) == 0 {
		fmt.Fprintln(env.Stdout, "No edge has an agent session open. On the edge: gitsi agent open")
		return nil
	}
	fmt.Fprintf(env.Stdout, "%-28s %-14s %-9s %-8s %s\n", "EDGE", "SYSTEM", "VERSION", "SINCE", "FOLDER")
	for _, s := range list {
		fmt.Fprintf(env.Stdout, "%-28s %-14s %-9s %-8s %s\n", s.Edge, s.OS+"/"+s.Arch, s.Version, s.Since.Local().Format("15:04"), s.Cwd)
	}
	return nil
}

// liveConfig reads the configuration again: a session lasts hours and the policy may change meanwhile (a variable for tests).
var liveConfig = config.Load

// allowed reports why feature may no longer be used. An unreadable configuration does not allow it.
func allowed(feature policy.Feature) error {
	cfg, err := liveConfig()
	if err != nil {
		return err
	}
	return policy.Check(cfg.Policy, feature)
}

// isTerminal reports whether the user can be asked (a variable for tests).
var isTerminal = func(r io.Reader) bool {
	f, ok := r.(*os.File)
	if !ok {
		return false
	}
	st, err := f.Stat()
	return err == nil && st.Mode()&os.ModeCharDevice != 0
}
