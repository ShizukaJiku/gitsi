// Package machinescmd exposes `gitsi machines`: the hub and the machines that use it, each with its alias. The register is the
// hub's (internal/machines); an edge asks for it.
package machinescmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/hubop"
	"github.com/ShizukaJiku/gitsi/internal/layout"
	"github.com/ShizukaJiku/gitsi/internal/machines"
	"github.com/ShizukaJiku/gitsi/internal/mailview"
	"github.com/ShizukaJiku/gitsi/internal/module"
	"github.com/ShizukaJiku/gitsi/internal/policy"
	"github.com/ShizukaJiku/gitsi/internal/version"
	"github.com/ShizukaJiku/gitsi/internal/watch"
)

type mod struct{}

// New returns the module.
func New() module.Module { return mod{} }

func (mod) Name() string { return "machines" }

func (mod) Commands() []module.Command {
	return []module.Command{{Name: "machines", JSON: true, Summary: "The hub and its edges, with their aliases (rename <machine> <alias>)",
		Roles: module.Both, NeedsHub: true, Run: machinesCmd,
		Complete: func(_ context.Context, _ *module.Env, args []string) []string {
			if len(args) == 0 {
				return []string{"rename"}
			}
			return nil
		}}}
}

// request is what an edge sends with each operation: who it is, so that asking also registers it.
type request struct {
	Me    machines.Machine `json:"me"`
	Who   string           `json:"who,omitempty"`
	Alias string           `json:"alias,omitempty"`
}

// HubOps are the operations an edge asks for.
func (mod) HubOps() []module.HubOp {
	op := func(name string, run func(*config.Config, request) (any, error)) module.HubOp {
		return module.HubOp{Name: name, Run: func(_ context.Context, env *module.Env, raw json.RawMessage, _ func(hubop.Event)) (any, error) {
			var req request
			if err := hubop.Args(raw, &req); err != nil {
				return nil, err
			}
			if err := machines.Of(env.Config).See(req.Me); err != nil {
				return nil, err
			}
			return run(env.Config, req)
		}}
	}
	return []module.HubOp{
		op("machines.list", func(cfg *config.Config, _ request) (any, error) { return rows(cfg) }),
		op("machines.rename", func(cfg *config.Config, req request) (any, error) {
			return machines.Of(cfg).Rename(req.Who, req.Alias)
		}),
	}
}

// me is this machine as it registers itself.
func me() (machines.Machine, error) {
	id, err := machines.LocalID()
	return machines.Machine{ID: id, Name: mailview.Me(), Version: version.Version}, err
}

// Roles and states of a row.
const (
	roleHub, roleEdge             = "hub", "edge"
	stateListening, stateNotHeard = "listening", "disconnected"
)

// row is one machine as `gitsi machines` shows it.
type row struct {
	machines.Machine
	Role     string `json:"role"`
	State    string `json:"state,omitempty"`     // an edge's watch session
	LastSeen string `json:"last_seen,omitempty"` // its last heartbeat
}

// rows joins, on the hub, the register with who listens: first the hub, then the edges. An edge older than 5.0 has no identity and
// shows with the name its watch session gives.
func rows(cfg *config.Config) ([]row, error) {
	self, err := me()
	if err != nil {
		return nil, err
	}
	reg := machines.Of(cfg)
	if err := reg.See(self); err != nil {
		return nil, err
	}
	list, err := reg.List()
	if err != nil {
		return nil, err
	}
	home, _ := os.UserHomeDir()
	seen, err := watch.Edges(filepath.FromSlash(path.Join(layout.ForHub(cfg, home).Home, "watch")), time.Now(), 90*time.Second)
	if err != nil {
		return nil, err
	}
	out := make([]row, 0, len(list)+len(seen))
	for _, m := range list {
		r := row{Machine: m, Role: roleEdge, State: stateNotHeard}
		if m.ID == self.ID {
			r.Role, r.State = roleHub, ""
		}
		out = append(out, r)
	}
	for _, e := range seen {
		name := e.User + "@" + e.Edge
		i := slices.IndexFunc(out, func(r row) bool { return strings.EqualFold(r.Name, name) })
		if i < 0 {
			if m, ok := machines.Find(list, name); ok && m.Name != name {
				continue // the heartbeat file of a name this machine no longer has
			}
			out = append(out, row{Machine: machines.Machine{Name: name, Version: e.Version}, Role: roleEdge, State: stateNotHeard})
			i = len(out) - 1
		}
		if out[i].Role == roleHub {
			continue
		}
		out[i].LastSeen = e.LastPing.Format(time.RFC3339)
		if e.Connected {
			out[i].State = stateListening
		}
	}
	slices.SortStableFunc(out, func(a, b row) int {
		if (a.Role == roleHub) != (b.Role == roleHub) {
			if a.Role == roleHub {
				return -1
			}
			return 1
		}
		return 0
	})
	return out, nil
}

func machinesCmd(ctx context.Context, env *module.Env, args []string) error {
	rest, err := module.ParseInterleaved(module.NewFlagSet("machines", env.Stderr), args)
	if err != nil {
		return err
	}
	if len(rest) != 0 && (len(rest) != 3 || rest[0] != "rename") {
		return errors.New("usage: gitsi machines   |   gitsi machines rename <machine> <alias>")
	}
	self, err := me()
	if err != nil {
		return err
	}
	onHub := env.Config.Role == config.RoleHub
	if len(rest) == 3 {
		var m machines.Machine
		if !onHub {
			err = env.CallHub(ctx, "machines.rename", request{Me: self, Who: rest[1], Alias: rest[2]}, &m, nil)
		} else if err = machines.Of(env.Config).See(self); err == nil {
			m, err = machines.Of(env.Config).Rename(rest[1], rest[2])
		}
		if err != nil {
			return err
		}
		if env.JSON {
			return env.PrintJSON(m)
		}
		fmt.Fprintln(env.Stdout, watch.Printable(fmt.Sprintf("%s is now %s", m.Name, m.Alias), 300))
		return nil
	}
	var list []row
	if onHub {
		list, err = rows(env.Config)
	} else {
		err = env.CallHub(ctx, "machines.list", request{Me: self}, &list, nil)
	}
	if err != nil {
		return err
	}
	if !onHub {
		keepReserves(env, list)
	}
	if env.JSON {
		return env.PrintJSON(list)
	}
	print := func(alias, role, name, ver, state string) {
		// what other machines say about themselves reaches this terminal without control characters
		fmt.Fprintln(env.Stdout, watch.Printable(fmt.Sprintf("%-14s %-5s %-32s %-9s %s", alias, role, name, ver, state), 300))
	}
	print("ALIAS", "ROLE", "NAME", "VERSION", "STATE")
	unnamed := false
	for _, r := range list {
		alias, state := r.Alias, r.State
		if alias == "" {
			alias = "-"
			unnamed = unnamed || r.ID != ""
		}
		if r.Reserve != (machines.Reserve{}) && r.Role == roleEdge {
			state += ", can become the hub"
		}
		if r.ID == self.ID {
			state = strings.TrimSpace(state + "  (this machine)")
		}
		print(alias, r.Role, r.Name, r.Version, state)
	}
	if unnamed {
		fmt.Fprintln(env.Stdout, "\nGive one an alias: gitsi machines rename <name> <alias>")
	}
	return nil
}

// keepReserves brings up to date, on an edge, the machines that may become the hub: watch does it too, but not everyone runs it.
func keepReserves(env *module.Env, list []row) {
	reserves := []machines.Machine{}
	for _, r := range list {
		if r.Reserve != (machines.Reserve{}) && r.Role == roleEdge {
			reserves = append(reserves, r.Machine)
		}
	}
	news, err := machines.KeepReserves(reserves)
	if err != nil {
		fmt.Fprintf(env.Stderr, "Warning: the machines that may become the hub could not be saved: %v\n", err)
	}
	for _, line := range news {
		fmt.Fprintln(env.Stderr, watch.Printable(line, 300))
		_ = policy.Audit(env.Config.Policy, "hub.reserves", line)
	}
}
