package doctor

import (
	"context"
	"errors"
	"fmt"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/module"
)

// check is the diagnosis, with two levels:
//
//	(nothing) everything that changes nothing: tools, network, login, hub layout, -L tunnel, protocol and version, with a
//	          report to paste (on the edge); on the hub, the hub's diagnosis
//	--active  also tests sending and running (only when the send/exec policy is already enabled)
func check(ctx context.Context, env *module.Env, args []string) error {
	fs := module.NewFlagSet("check", env.Stderr)
	active := fs.Bool("active", false, "also send a test text to the mailbox and run 'hostname' (only when the send/exec policy is enabled)")
	out := fs.String("out", "", "report file (default ~/.gitsi/verify-report.txt)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if env.Config.Role == config.RoleHub {
		if *active || *out != "" {
			return errors.New("-active and -out only apply on an edge: here, run gitsi check without them")
		}
		if !env.JSON {
			header(env.Stdout)
		}
		err := report(env.Stdout, HubChecks(ctx, env.Config, systemDeps()), Mode{Quiet: env.Quiet, JSON: env.JSON})
		if !env.JSON && !env.Quiet {
			fmt.Fprintln(env.Stdout, reviewNotice)
		}
		return err
	}
	return verify(ctx, env, *active, *out)
}
