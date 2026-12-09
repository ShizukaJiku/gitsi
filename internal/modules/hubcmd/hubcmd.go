// Package hubcmd exposes `gitsi __hub`: the hub serves one operation an edge asked for, by the contract in docs/HUB-OPS.md.
// The operations come from the modules that own them (module.HubOpsProvider), gathered by app; this package knows none.
package hubcmd

import (
	"context"
	"errors"
	"fmt"

	"github.com/ShizukaJiku/gitsi/internal/hub"
	"github.com/ShizukaJiku/gitsi/internal/hubop"
	"github.com/ShizukaJiku/gitsi/internal/module"
	"github.com/ShizukaJiku/gitsi/internal/opsrelay"
)

type mod struct{ ops map[string]module.HubOp }

// New returns the module serving these operations. Two operations with one name are a programming error.
func New(ops []module.HubOp) module.Module {
	m := mod{ops: map[string]module.HubOp{}}
	for _, op := range ops {
		if _, dup := m.ops[op.Name]; dup || op.Name == "" || op.Run == nil {
			panic(fmt.Sprintf("hub operation %q declared twice or incomplete", op.Name))
		}
		m.ops[op.Name] = op
	}
	return m
}

func (mod) Name() string { return "hub-ops" }

func (m mod) Commands() []module.Command {
	return []module.Command{{
		Name:    "__hub",
		Summary: "(hub) serve one operation an edge asked for (docs/HUB-OPS.md)",
		Roles:   module.Both, // it always answers the contract; on a machine that is not a hub, with "forbidden"
		Hidden:  true,
		Run:     m.run,
	}}
}

func (m mod) run(ctx context.Context, env *module.Env, args []string) error {
	if len(args) > 0 {
		return errors.New("usage: gitsi __hub (the request comes on stdin; docs/HUB-OPS.md)")
	}
	return hubop.Serve(ctx, env.Stdin, env.Stdout, env.Stderr, module.HubLookup(env, m.ops))
}

// HubHandler is the factory `gitsi serve` registers: the same operations over a session, for the edge's quick calls
// (internal/opsrelay). It announces the capability; the lookup is the one `__hub` uses.
func HubHandler(env *module.Env) (hub.Router, []string) {
	return opsrelay.Router{Lookup: module.HubLookup(env, env.HubOps)}, []string{opsrelay.Cap}
}
