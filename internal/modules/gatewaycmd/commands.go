// Package gatewaycmd registers the native TCP gateway as a Gitsi CLI module.
package gatewaycmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/gateway"
	"github.com/ShizukaJiku/gitsi/internal/hubclient"
	"github.com/ShizukaJiku/gitsi/internal/mailview"
	"github.com/ShizukaJiku/gitsi/internal/module"
	"github.com/ShizukaJiku/gitsi/internal/policy"
)

type mod struct{}

// New returns the gateway module for the Gitsi CLI.
func New() module.Module { return mod{} }

func (mod) Name() string { return "gateway" }

type definition struct {
	name, summary, usage string
	roles                module.Roles
	flags                []string
}

var commands = []definition{
	{"up", "Start the gateway or connect the edge in the foreground", "up [-listen address] [-id edge] [-token-file path]", module.Both, []string{"-listen", "-id", "-token-file"}},
	{"down", "Stop the local gateway process", "down", module.Both, nil},
	{"status", "Show the local gateway role and runtime status", "status", module.Both, nil},
	{"listener", "List or stage the hub TCP listeners", "listener list|show|add|set|remove [name]", module.Hub, []string{"-port", "-network", "-consumer", "-edge-only"}},
	{"profile", "Stage the local or edge destination of a listener", "profile set <listener> <local|edge>", module.Hub, []string{"-address", "-edge", "-target", "-revision"}},
	{"switch", "Select local or edge for new connections", "switch <listener> <local|edge>", module.Hub, nil},
	{"edge", "Inspect connected gateway edges or manage their trust", "edge list|show|trust|revoke [id] [-public-key-file path]", module.Hub, []string{"-public-key-file", "-token-file"}},
	{"target", "List or stage TCP destinations owned by the edge", "target list|show|add|set|remove [name]", module.Edge, []string{"-address", "-consumer"}},
	{"check", "Check TCP reachability without switching profiles", "check <listener|target> [-profile local|edge]", module.Both, []string{"-profile"}},
	{"config", "Review, validate or apply the staged configuration", "config validate|diff|apply|discard", module.Both, nil},
	{"revision", "Inspect or restore a published configuration revision", "revision list|show|rollback [revision]", module.Both, nil},
	{"connection", "List active gateway connections", "connection list", module.Both, nil},
	{"logs", "Show gateway connection metadata", "logs [-connection id]", module.Both, []string{"-connection"}},
}

func (mod) Commands() []module.Command {
	result := make([]module.Command, 0, len(commands))
	for _, def := range commands {
		command := module.Command{Group: "gateway", Name: def.name, Summary: def.summary, JSON: true, Roles: def.roles, Flags: def.flags,
			Run: func(ctx context.Context, env *module.Env, args []string) error { return run(ctx, env, def, args) }}
		if def.name == "up" {
			command.Feature, command.NeedsHub = policy.Gateway, true
		}
		result = append(result, command)
	}
	return result
}

func run(ctx context.Context, env *module.Env, def definition, args []string) error {
	fs := module.NewFlagSet("gateway "+def.usage, env.Stderr)
	cmd := gateway.Command{Verb: def.name}
	var opts struct{ listen, id, token, publicKey string }
	for _, flag := range def.flags {
		switch flag {
		case "-listen":
			fs.StringVar(&opts.listen, "listen", "", "control bind address (hub; default loopback)")
		case "-id":
			fs.StringVar(&opts.id, "id", "", "trusted edge identity")
		case "-public-key-file":
			fs.StringVar(&opts.publicKey, "public-key-file", "", "public key already paired with the Gitsi hub; - reads it from the input")
		case "-token-file":
			fs.StringVar(&opts.token, "token-file", "", "file containing the edge's shared secret")
		case "-edge-only":
			fs.BoolVar(&cmd.EdgeOnly, "edge-only", false, "configure a single edge destination")
		case "-port":
			fs.IntVar(&cmd.Port, "port", 0, "TCP listener port")
		case "-network":
			fs.StringVar(&cmd.Network, "network", "", "configured private client network (default loopback)")
		case "-consumer":
			fs.StringVar(&cmd.Consumer, "consumer", "", "consumer assigned to this listener or target")
		case "-address":
			fs.StringVar(&cmd.Address, "address", "", "destination host:port")
		case "-edge":
			fs.StringVar(&cmd.Edge, "edge", "", "edge identity")
		case "-target":
			fs.StringVar(&cmd.Target, "target", "", "logical edge destination")
		case "-revision":
			fs.Uint64Var(&cmd.Revision, "revision", 0, "immutable published edge revision")
		case "-profile":
			fs.StringVar(&cmd.Profile, "profile", "", "profile to check (default active)")
		case "-connection":
			fs.StringVar(&cmd.Name, "connection", "", "restrict output to this connection ID")
		}
	}
	pos, err := module.ParseInterleaved(fs, args)
	if err != nil {
		return err
	}
	if err := parsePositionals(&cmd, pos); err != nil {
		return usage(env, "usage: gitsi gateway %s", def.usage)
	}
	local, err := gateway.LocalOptions()
	if err != nil {
		return err
	}
	if def.name == "up" {
		local.Edge = env.Config.Role == config.RoleEdge
		local.Listen, local.ID = opts.listen, opts.id
		if local.Edge {
			local.Who = mailview.Me()
		}
		if !local.Edge && (opts.id != "" || opts.token != "") {
			return usage(env, "-id and -token-file are edge startup options")
		}
		if local.Edge {
			if opts.token != "" {
				token, err := gateway.ReadToken(opts.token)
				if err != nil {
					return err
				}
				local.Token = token
			} else {
				local.IdentityFile = env.Config.Hub.KeyFile
			}
			local.Allowed = func() bool {
				current, err := config.Load()
				return err == nil && current.Role == config.RoleEdge && current.Policy.AllowGateway
			}
		}
		if !env.Quiet && !env.JSON {
			fmt.Fprintln(env.Stderr, "Gateway running in the foreground; Ctrl+C stops it.")
		}
		_ = policy.Audit(env.Config.Policy, "gateway.up", string(env.Config.Role))
		return gateway.Run(ctx, local, func(ctx context.Context) (*hubclient.Conn, error) {
			return hubclient.Dial(ctx, env.Transport, gateway.Capability)
		})
	}
	if cmd.Verb == "edge" && cmd.Action == "trust" {
		if opts.publicKey != "" {
			if opts.token != "" {
				return usage(env, "choose -public-key-file or -token-file")
			}
			key, err := readPublicKey(env, opts.publicKey)
			if err != nil {
				return fmt.Errorf("read edge public key: %w", err)
			}
			cmd.PublicKey = string(key)
		} else {
			cmd.Token, err = gateway.ReadToken(opts.token)
			if err != nil {
				return err
			}
		}
	} else if opts.publicKey != "" {
		return usage(env, "-public-key-file applies to edge trust")
	} else if opts.token != "" {
		return usage(env, "-token-file applies to edge trust or edge startup")
	}
	if env.Config.Role == config.RoleEdge && cmd.Profile != "" {
		return usage(env, "-profile applies to a hub listener")
	}
	value, err := gateway.Call(ctx, local, cmd)
	if errors.Is(err, gateway.ErrNotRunning) {
		switch cmd.Verb {
		case "status": // a state, not a failure
			feature := "off"
			if env.Config.Policy.AllowGateway {
				feature = "on"
			}
			return env.PrintJSON(map[string]any{"running": false, "role": string(env.Config.Role), "gateway_feature": feature,
				"start": "gitsi gateway up"})
		case "logs": // connections.log is the history: it is read without the process
			return env.PrintJSON(gateway.ReadLog(local.Directory, cmd.Name))
		case "edge": // trust is a file the gateway reads when it starts
			value, err := gateway.Offline(local, cmd)
			if err != nil {
				return err
			}
			if !env.Quiet {
				fmt.Fprintln(env.Stderr, "The gateway is not running here: this is what it will use when it starts (gitsi gateway up).")
			}
			return env.PrintJSON(value)
		}
	}
	if err != nil {
		return gateway.Blocked(local, err)
	}
	if env.Quiet && !env.JSON {
		return nil
	}
	return env.PrintJSON(value)
}

// readPublicKey reads the key from a file, or from the input with "-".
func readPublicKey(env *module.Env, path string) ([]byte, error) {
	if path == "-" {
		return io.ReadAll(io.LimitReader(env.Stdin, 8193))
	}
	return os.ReadFile(path)
}

func parsePositionals(cmd *gateway.Command, pos []string) error {
	invalid := fmt.Errorf("invalid arguments")
	switch cmd.Verb {
	case "up", "down", "status", "logs":
		if len(pos) == 0 {
			return nil
		}
	case "check":
		if len(pos) == 1 {
			cmd.Name = pos[0]
			return nil
		}
	case "switch":
		if len(pos) == 2 {
			cmd.Name, cmd.Profile = pos[0], pos[1]
			return nil
		}
	case "profile":
		if len(pos) == 3 && pos[0] == "set" {
			cmd.Action, cmd.Name, cmd.Profile = pos[0], pos[1], pos[2]
			return nil
		}
	case "config", "connection":
		if len(pos) == 0 && cmd.Verb == "connection" { // bare, it lists
			cmd.Action = "list"
			return nil
		}
		if len(pos) == 1 {
			cmd.Action = pos[0]
			return nil
		}
	case "listener", "target", "edge", "revision":
		if len(pos) == 0 { // bare, it lists
			cmd.Action = "list"
			return nil
		}
		if len(pos) == 1 && pos[0] == "list" {
			cmd.Action = pos[0]
			return nil
		}
		if len(pos) == 2 && !strings.EqualFold(pos[0], "list") {
			cmd.Action, cmd.Name = pos[0], pos[1]
			if cmd.Verb == "revision" {
				n, err := strconv.ParseUint(cmd.Name, 10, 64)
				if err != nil || n == 0 {
					return invalid
				}
				cmd.Revision = n
			}
			return nil
		}
	}
	return invalid
}

func usage(env *module.Env, format string, values ...any) error {
	fmt.Fprintf(env.Stderr, format+"\n", values...)
	return &module.ExitError{Code: 2}
}
