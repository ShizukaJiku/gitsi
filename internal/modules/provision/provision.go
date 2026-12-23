// Package provision sets the machines up: `setup edge` configures the edge and `setup hub` provisions the hub (OpenSSH, a
// firewall rule limited to the edge, the public key, PowerShell as the default shell, local AllowTcpForwarding). It also holds
// `setup move`, `setup key`, `config` and `uninstall`.
package provision

import (
	"context"

	"github.com/ShizukaJiku/gitsi/internal/module"
)

type mod struct{ removeCompletion func(context.Context) error }

// New returns the module; uninstall removes tab completion with the function app passes.
func New(removeCompletion func(context.Context) error) module.Module {
	return mod{removeCompletion}
}

func (mod) Name() string { return "provision" }

func (m mod) Commands() []module.Command {
	return []module.Command{
		{Group: "setup", Name: "hub", JSON: true, Summary: "Set this machine up as the hub or admit an edge; ls, rm: its edges", Roles: module.Both, Run: setupHubCmd, Flags: []string{"-dry-run", "-edge", "-edge-ip", "-home", "-host", "-off", "-port", "-public-key", "-public-key-file", "-repos-dir", "-reserve", "-tunnel", "-user"}},
		{Group: "setup", Name: "edge", Summary: "Set this machine up as an edge (-host, -user)", Roles: module.Both, Run: initCmd, Flags: []string{"-alias", "-host", "-hostkey", "-key", "-port", "-tunnel", "-tunnel-command", "-user", "-yes"}},
		{Group: "setup", Name: "move", Summary: "Copy what this hub holds to another one, which is not a reserve", Roles: module.Both, Run: setupMoveCmd, Flags: []string{"-dry-run", "-host", "-key", "-port", "-user", "-yes"}},
		{Group: "move", Name: "here", Summary: "Make this machine the hub, and the hub one of its edges", Roles: module.Edge, NeedsHub: true, Run: moveHereCmd, Flags: []string{"-dry-run", "-force", "-yes"}},
		{Name: "__copy-reserves", Summary: "(hub) bring the copies of its reserves up to date", Roles: module.Both, Hidden: true, Run: copyToReserves},
		{Name: loadImagesName, Summary: "(reserve) take the Docker images the hub sends", Roles: module.Both, Hidden: true, Run: loadImages},
		{Name: "__move", Summary: "(hub) hand over to the machine that asked for it", Roles: module.Both, Hidden: true, Run: moveWorker},
		{Group: "setup", Name: "tunnel-token", Summary: "Save the service token of the hub's tunnel (read from stdin)", Roles: module.Edge, Run: tunnelTokenCmd, Flags: []string{"-remove"}},
		{Group: "setup", Name: "key", Summary: "Change the edge's SSH key without losing access", Roles: module.Edge, NeedsHub: true, Run: setupKeyCmd, Flags: []string{"-key", "-old", "-retire-old"}},
		{Name: "config", Summary: "Show or change the configuration (show, get, set, path)", Roles: module.Both, Run: configCmd, Complete: completeConfig},
		{Name: "uninstall", Summary: "Remove gitsi from this machine (asks first; -dry-run)", Roles: module.Both, Run: m.uninstallCmd, Flags: []string{"-dry-run", "-yes"}},
	}
}
