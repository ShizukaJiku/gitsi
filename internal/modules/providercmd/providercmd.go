// Package providercmd manages the edge's providers: named commands that a devstack target may ask the edge to serve.
package providercmd

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/module"
	"github.com/ShizukaJiku/gitsi/internal/policy"
	"github.com/ShizukaJiku/gitsi/internal/safe"
)

type mod struct{}

// New returns the module.
func New() module.Module { return mod{} }

func (mod) Name() string { return "provider" }

func (mod) Commands() []module.Command {
	return []module.Command{
		{Group: "provider", Name: "add", Summary: "Define a command the edge offers to a devstack target", Roles: module.Edge,
			Feature: policy.Gateway, Run: add},
		{Group: "provider", Name: "ls", JSON: true, Summary: "List the providers defined on this edge", Roles: module.Edge, Run: ls},
		{Group: "provider", Name: "rm", Summary: "Remove a provider", Roles: module.Edge, Run: rm},
	}
}

const addUsage = "usage: gitsi provider add <name> -- <command> [args...]"

func add(_ context.Context, env *module.Env, args []string) error {
	fs := module.NewFlagSet("provider add", env.Stderr)
	if err := fs.Parse(args); err != nil {
		return err
	}
	pos := fs.Args()
	if len(pos) < 2 {
		return errors.New(addUsage)
	}
	name, argv := pos[0], pos[1:]
	if argv[0] == "--" { // flag parsing stops at the name, so the separator reaches us
		argv = argv[1:]
	}
	if len(argv) == 0 {
		return errors.New(addUsage)
	}
	if err := safe.Name("provider", name); err != nil {
		return err
	}
	if name == "azd-token" {
		return errors.New("azd-token is built in")
	}
	if err := env.Config.Update(func(c *config.Config) error {
		if c.Providers == nil {
			c.Providers = map[string][]string{}
		}
		c.Providers[name] = argv
		return nil
	}); err != nil {
		return err
	}
	// the program only: its arguments may hold a secret
	_ = policy.Audit(env.Config.Policy, "provider.add", name+" runs "+argv[0])
	fmt.Fprintf(env.Stdout, "%s: %s\n", name, strings.Join(argv, " "))
	return nil
}

func ls(_ context.Context, env *module.Env, args []string) error {
	fs := module.NewFlagSet("provider ls", env.Stderr)
	pos, err := module.ParseInterleaved(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return errors.New("usage: gitsi provider ls")
	}
	names := make([]string, 0, len(env.Config.Providers))
	for name := range env.Config.Providers {
		names = append(names, name)
	}
	slices.Sort(names)
	if env.JSON {
		type entry struct {
			Name    string   `json:"name"`
			Builtin bool     `json:"builtin,omitempty"`
			Command []string `json:"command,omitempty"`
		}
		list := []entry{{Name: "azd-token", Builtin: true}}
		for _, name := range names {
			list = append(list, entry{Name: name, Command: env.Config.Providers[name]})
		}
		return env.PrintJSON(list)
	}
	fmt.Fprintln(env.Stdout, "azd-token: built in (Azure access tokens from `azd auth token`)")
	for _, name := range names {
		fmt.Fprintf(env.Stdout, "%s: %s\n", name, strings.Join(env.Config.Providers[name], " "))
	}
	return nil
}

func rm(_ context.Context, env *module.Env, args []string) error {
	fs := module.NewFlagSet("provider rm", env.Stderr)
	pos, err := module.ParseInterleaved(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return errors.New("usage: gitsi provider rm <name>")
	}
	if err := env.Config.Update(func(c *config.Config) error {
		if _, ok := c.Providers[pos[0]]; !ok {
			return fmt.Errorf("there is no provider %q (see gitsi provider ls)", pos[0])
		}
		delete(c.Providers, pos[0])
		return nil
	}); err != nil {
		return err
	}
	_ = policy.Audit(env.Config.Policy, "provider.rm", pos[0])
	return nil
}
