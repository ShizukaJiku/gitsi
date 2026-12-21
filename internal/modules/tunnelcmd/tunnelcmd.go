// Package tunnelcmd is the edge's own tunnel client: `gitsi tunnel-proxy <host>`, the ProxyCommand that carries ssh to a hub
// behind a WebSocket tunnel without installing anything else (D49).
package tunnelcmd

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"

	"github.com/ShizukaJiku/gitsi/internal/module"
	"github.com/ShizukaJiku/gitsi/internal/wstunnel"
)

type mod struct{}

// New returns the module.
func New() module.Module { return mod{} }

func (mod) Name() string { return "tunnel" }

func (mod) Commands() []module.Command {
	return []module.Command{{
		Name:    "tunnel-proxy",
		Summary: "Carry ssh through a WebSocket tunnel to the hub (hub.tunnel_command: gitsi tunnel-proxy %h)",
		Roles:   module.Edge,
		Hidden:  true, // ssh runs it, not the user
		Run:     proxy,
	}}
}

// tlsConfig replaces the system's TLS configuration in tests.
var tlsConfig *tls.Config

// proxy connects its stdin and stdout, which are ssh's, to the hub through the tunnel at host. Everything it says goes to
// stderr: stdout is ssh's connection.
func proxy(ctx context.Context, env *module.Env, args []string) error {
	if len(args) != 1 || args[0] == "" || args[0][0] == '-' {
		return errors.New("usage: gitsi tunnel-proxy <host>   (as hub.tunnel_command: gitsi tunnel-proxy %h)")
	}
	tok, found, err := wstunnel.LoadToken()
	if err != nil {
		return err
	}
	var header map[string][]string
	if found {
		header = tok.Header()
	}
	c, err := wstunnel.Dial(ctx, args[0], header, tlsConfig)
	if refused := (*wstunnel.RefusedError)(nil); errors.As(err, &refused) {
		hint := "the tunnel's access policy may require a service token: gitsi setup tunnel-token"
		switch {
		case refused.HubDown():
			hint = "the hub's side of the tunnel does not answer: is the hub on, and its tunnel running?"
		case found:
			hint = "the service token may be wrong or expired: save a new one with gitsi setup tunnel-token"
		}
		return fmt.Errorf("%w; %s", err, hint)
	}
	if err != nil {
		return err
	}
	return wstunnel.Pipe(c, env.Stdin, env.Stdout)
}
