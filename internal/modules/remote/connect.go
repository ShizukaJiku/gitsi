package remote

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/machines"
	"github.com/ShizukaJiku/gitsi/internal/mailview"
	"github.com/ShizukaJiku/gitsi/internal/module"
	"github.com/ShizukaJiku/gitsi/internal/policy"
	"github.com/ShizukaJiku/gitsi/internal/transport"
	"github.com/ShizukaJiku/gitsi/internal/version"
	"github.com/ShizukaJiku/gitsi/internal/watch"
)

// Reacher is the way to a machine that can become the hub, after checking its host key (provision.Reach, passed in by app).
type Reacher func(ctx context.Context, cfg *config.Config, m machines.Machine) (transport.Sheller, error)

// introduced says whether args name a machine the hub introduced to this edge: it is reached without the hub, even when that is off.
func introduced(args []string) bool {
	if len(args) != 1 {
		return false
	}
	list, err := machines.KnownReserves()
	_, ok := machines.Find(list, args[0])
	return err == nil && ok
}

func completeMachine(_ context.Context, env *module.Env, args []string) []string {
	if len(args) != 0 {
		return nil
	}
	list, _ := machines.KnownReserves()
	if env.Config.Role == config.RoleHub {
		list, _ = machines.Of(env.Config).Reserves("")
	}
	var names []string
	for _, m := range list {
		names = append(names, m.Label())
	}
	return names
}

// find looks up who, as an alias or a name. ok is false when it is the hub this edge uses.
func find(ctx context.Context, env *module.Env, who string) (m machines.Machine, ok bool, err error) {
	self, err := machines.LocalID()
	if err != nil {
		return m, false, err
	}
	onHub := env.Config.Role == config.RoleHub
	if !onHub {
		if strings.EqualFold(who, "hub") {
			return m, false, nil
		}
		known, err := machines.KnownReserves()
		if err != nil {
			return m, false, err
		}
		if m, ok := machines.Find(known, who); ok {
			return m, true, nil
		}
	}
	var hub string // its identity
	var list []machines.Machine
	if onHub {
		hub = self
		list, err = machines.Of(env.Config).List()
	} else {
		var rows []struct {
			machines.Machine
			Role string `json:"role"`
		}
		me := machines.Machine{ID: self, Name: mailview.Me(), Version: version.Version}
		err = env.CallHub(ctx, "machines.list", map[string]any{"me": me}, &rows, nil)
		for _, r := range rows {
			list = append(list, r.Machine)
			if r.Role == "hub" {
				hub = r.ID
			}
		}
	}
	if err != nil {
		return m, false, err
	}
	m, ok = machines.Find(list, who)
	label := watch.Printable(m.Label(), 100)
	switch {
	case !ok && !(onHub && strings.EqualFold(who, "hub")):
		return m, false, fmt.Errorf("no machine called %q; see them with: gitsi machines", who)
	case !ok || m.ID == self:
		return m, false, errors.New("that is this machine")
	case m.ID == hub && hub != "":
		return m, false, nil
	case m.Reserve == (machines.Reserve{}):
		return m, false, fmt.Errorf("%s accepts no connections: only the hub does, and the machines prepared to become it (there: gitsi setup hub -reserve). A command there, while it keeps 'gitsi agent open': gitsi agent run -edge %s -- <command...>", label, label)
	case m.Reserve.Valid() != nil:
		return m, false, fmt.Errorf("the hub describes %s in a way that is not valid", label)
	}
	return m, true, nil
}

// connect opens the shell of the hub, or of another machine that accepts connections, in this terminal.
func (m mod) connect(ctx context.Context, env *module.Env, args []string) error {
	fs := module.NewFlagSet("connect", env.Stderr)
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 1 {
		return errors.New("usage: gitsi connect [machine]   (one command and back: gitsi run <command...>)")
	}
	if fs.NArg() == 0 && env.Config.Role == config.RoleHub {
		return errors.New("this machine is the hub: gitsi connect <machine>. See them with: gitsi machines")
	}
	if !atTerminal(env) {
		return errors.New("connect needs a terminal: from a script, use gitsi run <command...>")
	}
	name, target := "the hub", env.Config.Hub.User+"@"+env.Config.Hub.Host
	sh, ok := env.Transport.(transport.Sheller)
	if fs.NArg() == 1 {
		other, away, err := find(ctx, env, fs.Arg(0))
		if err != nil {
			return err
		}
		if away {
			end := env.Progress().Phase("Looking for " + watch.Printable(other.Label(), 100))
			sh, err = m.reach(ctx, env.Config, other)
			end()
			if err != nil {
				return err
			}
			name, target, ok = watch.Printable(other.Label(), 100), other.Reserve.User+"@"+other.Reserve.Host, true
		}
	}
	if !ok {
		return errors.New("this connection to the hub cannot open a shell")
	}
	_ = policy.Audit(env.Config.Policy, "connect", target)
	if !env.Quiet {
		fmt.Fprintf(env.Stderr, "Connecting to %s. 'exit' comes back to this machine.\n", name)
	}
	code, err := sh.Shell(ctx, env.Stdin, env.Stdout, env.Stderr)
	if err != nil {
		return err
	}
	if code != 0 {
		return &module.ExitError{Code: code}
	}
	return nil
}
