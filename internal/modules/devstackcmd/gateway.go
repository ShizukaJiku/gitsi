package devstackcmd

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os/exec"
	"slices"
	"strings"

	"github.com/ShizukaJiku/gitsi/internal/devstack"
	"github.com/ShizukaJiku/gitsi/internal/gateway"
	"github.com/ShizukaJiku/gitsi/internal/module"
)

type control func(context.Context, gateway.Command) (json.RawMessage, error)

type targetStatus struct {
	Target struct {
		Address  string
		Consumer string
	}
	Revision uint64
}

type edgeGateway struct {
	watch      <-chan error
	call       control
	candidates map[string]*gateway.DevstackListener
}

type destination struct {
	component string
	name      string
	spec      devstack.Target
	address   string
}

func hasRemote(p *devstack.Plan) bool {
	return p != nil && slices.ContainsFunc(p.Components, func(item devstack.Planned) bool { return item.Kind == "remote" })
}

// servedBy starts the state of a destination an edge serves now; any other state means the stack cannot reach it.
const servedBy = "served by "

// available reports whether a destination state from observeGateway is one an edge serves now.
func available(status string) bool { return strings.HasPrefix(status, servedBy) }

// providerHandler answers for a target the edge serves itself: azd-token is built in, any other name must be a command the
// edge owner defined here. The hub never supplies the command, only the name.
func providerHandler(env *module.Env, name string) (http.Handler, error) {
	if name == "azd-token" {
		return gateway.TokenHandler(gateway.AzdToken), nil
	}
	argv, ok := env.Config.Providers[name]
	if !ok || len(argv) == 0 {
		return nil, fmt.Errorf("this edge has no provider %q: add it with `gitsi provider add %s -- <command> [args...]`", name, name)
	}
	if _, err := exec.LookPath(argv[0]); err != nil {
		return nil, fmt.Errorf("the command of provider %q is not available on this edge: %w", name, err)
	}
	return gateway.CommandHandler(argv), nil
}
