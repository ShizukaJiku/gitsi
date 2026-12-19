// Package policycmd shows and changes the policy of sensitive features.
package policycmd

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/ShizukaJiku/gitsi/internal/module"
	"github.com/ShizukaJiku/gitsi/internal/policy"
	"github.com/ShizukaJiku/gitsi/internal/progress"
)

type mod struct{}

// New returns the module.
func New() module.Module { return mod{} }

func (mod) Name() string { return "policy" }

func (mod) Commands() []module.Command {
	return []module.Command{{
		Name:    "policy",
		JSON:    true,
		Summary: "Optional features: show them, or policy set <feature> on|off",
		Roles:   module.Both,
		Run:     run,
		Flags:   []string{"-yes"},
		Complete: func(_ context.Context, _ *module.Env, args []string) []string {
			switch len(args) {
			case 0:
				return []string{"set"}
			case 1:
				var out []string
				for _, f := range policy.All {
					out = append(out, string(f))
				}
				return out
			case 2:
				return []string{"on", "off"}
			}
			return nil
		},
	}}
}

func run(_ context.Context, env *module.Env, args []string) error {
	p := &env.Config.Policy
	if len(args) == 0 && env.JSON {
		state := map[string]bool{"audit": p.Audit}
		for _, f := range policy.All {
			v, _ := policy.Field(p, f)
			state[string(f)] = *v
		}
		return env.PrintJSON(state)
	}
	if len(args) == 0 {
		for _, f := range policy.All {
			v, _ := policy.Field(p, f)
			fmt.Fprintf(env.Stdout, "%-10s %s\n", f, progress.OnOff(*v))
		}
		fmt.Fprintf(env.Stdout, "%-10s %v\n", "audit", p.Audit)
		return nil
	}
	fs := module.NewFlagSet("policy set", env.Stderr)
	yes := fs.Bool("yes", false, "do not ask for confirmation")
	args, err := module.ParseInterleaved(fs, args)
	if err != nil {
		return err
	}
	if len(args) != 3 || args[0] != "set" {
		return errors.New("usage: gitsi policy set <send|take|services|exec|clip|gateway|agentexec|egress> <on|off> [-yes]")
	}
	v, err := policy.Field(p, policy.Feature(args[1]))
	if err != nil {
		return err
	}
	var want bool
	switch args[2] {
	case "on":
		want = true
	case "off":
		want = false
	default:
		return errors.New("the value must be on or off")
	}
	if want && !*v && !*yes {
		// over ssh without a terminal the input stays open and nobody can answer: the question would wait forever
		if in, ok := env.Stdin.(*os.File); ok && !progress.IsTerminal(in) {
			return fmt.Errorf("enabling %q asks for confirmation, and there is no terminal here to answer in. It %s\nTo enable it without the question, add -yes at the end", args[1], policy.Effects[policy.Feature(args[1])])
		}
		fmt.Fprintf(env.Stdout, "Enable %q: it %s\nContinue? (y/N): ", args[1], policy.Effects[policy.Feature(args[1])])
		line, _ := bufio.NewReader(env.Stdin).ReadString('\n')
		if a := strings.ToLower(strings.TrimSpace(line)); a != "y" && a != "yes" {
			return errors.New("cancelled")
		}
	}
	if err := policy.Set(env.Config, policy.Feature(args[1]), want); err != nil {
		return err
	}
	fmt.Fprintf(env.Stdout, "%s: %s\n", args[1], progress.OnOff(want))
	return nil
}
