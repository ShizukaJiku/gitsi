// Package statuscmd exposes `gitsi status`: the state at a glance (the hub and its version, the mailbox, the jobs, the listening
// edges and the repo of the current folder). Each piece comes from a read-only probe of the module that knows it; app gathers them
// here (statuscmd.New(...)) so no module depends on another.
package statuscmd

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/module"
	"github.com/ShizukaJiku/gitsi/internal/transport"
	"github.com/ShizukaJiku/gitsi/internal/version"
)

// Probe is one line of `gitsi status`: a read-only query that returns a short summary.
type Probe struct {
	Label string
	Roles module.Roles
	// NeedsHub: on the edge, it queries the hub. When the hub does not answer, it is not attempted (each attempt would wait for
	// its own deadline).
	NeedsHub bool
	// Run returns the text to show and the same as data, for --json (nil: there is none).
	Run func(ctx context.Context, env *module.Env) (string, any, error)
}

// probeTimeout bounds each query: status is for a quick look, not for waiting.
const probeTimeout = 20 * time.Second

type mod struct{ probes []Probe }

// New returns the module with the probes app passes, in display order.
func New(probes ...Probe) module.Module { return mod{probes: probes} }

func (mod) Name() string { return "status" }

func (m mod) Commands() []module.Command {
	return []module.Command{{
		Name:     "status",
		JSON:     true,
		Shortcut: true,
		Summary:  "State at a glance: hub, mailbox, jobs and current repo",
		Roles:    module.Both,
		NeedsHub: true,
		Run:      m.run,
	}}
}

// line is one row of the result (also its JSON form).
type line struct {
	Label string `json:"label"`
	Text  string `json:"text,omitempty"`
	Data  any    `json:"data,omitempty"`
	Error string `json:"error,omitempty"`
}

func (m mod) run(ctx context.Context, env *module.Env, args []string) error {
	if len(args) > 0 {
		return errors.New("usage: gitsi status")
	}
	role := env.Config.Role
	var lines []line
	var hubErr error
	if role == config.RoleEdge {
		l := line{Label: "hub"}
		if l.Text, l.Data, hubErr = hubLine(ctx, env); hubErr != nil {
			l.Error = hubErr.Error()
		}
		lines = append(lines, l)
	} else {
		lines = append(lines, line{Label: "machine", Text: "hub, gitsi " + version.Version, Data: map[string]string{"role": "hub", "version": version.Version}})
	}
	// The hub's line came first, to know whether it answers; the rest run at once (each hub query costs an SSH login) and are
	// printed in their order.
	probes := slices.DeleteFunc(slices.Clone(m.probes), func(p Probe) bool { return !p.Roles.Has(role) })
	rows := make([]line, len(probes))
	var wg sync.WaitGroup
	for i, p := range probes {
		rows[i] = line{Label: p.Label}
		if p.NeedsHub && role == config.RoleEdge && hubErr != nil {
			rows[i].Error = "no hub"
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			pctx, cancel := context.WithTimeout(ctx, probeTimeout)
			defer cancel()
			if text, data, err := p.Run(pctx, env); err != nil {
				rows[i].Error = err.Error()
			} else {
				rows[i].Text, rows[i].Data = text, data
			}
		}()
	}
	wg.Wait()
	// a query with nothing to say on this machine has no line
	lines = append(lines, slices.DeleteFunc(rows, func(l line) bool { return l.Text == "" && l.Error == "" && l.Data == nil })...)
	if env.JSON {
		if err := env.PrintJSON(lines); err != nil {
			return err
		}
	} else {
		for _, l := range lines {
			if l.Error != "" {
				fmt.Fprintf(env.Stdout, "%-9s error: %s\n", l.Label, l.Error)
			} else {
				fmt.Fprintf(env.Stdout, "%-9s %s\n", l.Label, l.Text)
			}
		}
	}
	return hubErr // a hub that does not answer is a failure (network or authentication exit code); the rest is information
}

// hubData is the hub's row as data.
type hubData struct {
	Address      string `json:"address"`
	Reachable    bool   `json:"reachable"`
	Version      string `json:"version,omitempty"`
	LocalVersion string `json:"local_version"`
	SameVersion  bool   `json:"same_version"`
	Tunnel       bool   `json:"tunnel,omitempty"` // reached through the tunnel (hub.tunnel_host): its address did not answer
}

// hubLine asks the hub (without the cache) and compares its version with this machine's.
func hubLine(ctx context.Context, env *module.Env) (string, any, error) {
	if env.RefreshLayoutFn == nil {
		return "", nil, errors.New("this machine has no hub configured")
	}
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	_, v, err := env.RefreshLayoutFn(ctx)
	data := hubData{Address: env.Config.Hub.Host, LocalVersion: version.Version}
	if err != nil {
		return "", data, err
	}
	// the hub announces its full version ("1.0.0 (commit ..., built ...)"): only the number is shown and compared
	if f := strings.Fields(v); len(f) > 0 {
		v = f[0]
	}
	data.Reachable, data.Version, data.SameVersion = true, v, v == version.Version
	via := ""
	if transport.Tunneling(env.Transport) {
		data.Tunnel, via = true, " through the tunnel ("+env.Config.Hub.TunnelHost+")"
	}
	text := fmt.Sprintf("%s answers%s, gitsi %s", env.Config.Hub.Host, via, v)
	switch {
	case v == version.Version:
		text += " (same as this machine)"
	case v != "":
		text += fmt.Sprintf(" and this machine %s (gitsi update)", version.Version)
	}
	return text, data, nil
}
