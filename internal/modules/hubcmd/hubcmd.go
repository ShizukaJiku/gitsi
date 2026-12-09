// Package hubcmd exposes `gitsi __hub`: the hub serves one operation an edge asked for, by the contract in docs/HUB-OPS.md.
// The operations come from the modules that own them (module.HubOpsProvider), gathered by app; this package knows none.
package hubcmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/hubop"
	"github.com/ShizukaJiku/gitsi/internal/module"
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
	return hubop.Serve(ctx, env.Stdin, env.Stdout, env.Stderr, func(name string) (hubop.Handler, error) {
		if env.Config.Role != config.RoleHub {
			return nil, &hubop.Error{Code: hubop.CodeForbidden, Message: "this machine is not a hub (its role is " + string(env.Config.Role) + ")",
				Hint: "check the hub's address on the edge (gitsi config show), or set this machine up with: gitsi setup hub"}
		}
		op, ok := m.ops[name]
		if !ok {
			return nil, &hubop.Error{Code: hubop.CodeUnknownOp, Message: "this hub has no operation " + name,
				Hint: "publish the same gitsi on both machines: on the hub, gitsi update -publish"}
		}
		return func(ctx context.Context, args json.RawMessage, emit func(hubop.Event)) (any, error) {
			return op.Run(ctx, env, args, emit)
		}, nil
	})
}
