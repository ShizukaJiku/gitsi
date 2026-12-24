package devstackcmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/devstack"
	"github.com/ShizukaJiku/gitsi/internal/gateway"
	"github.com/ShizukaJiku/gitsi/internal/module"
	"github.com/ShizukaJiku/gitsi/internal/procx"
	"github.com/ShizukaJiku/gitsi/internal/version"
)

type gatewayResult struct {
	Data    json.RawMessage
	Failure string
}

func gatewayControl(ctx context.Context, env *module.Env, args []string) error {
	raw, err := io.ReadAll(io.LimitReader(env.Stdin, 128<<10))
	var cmd gateway.Command
	if err != nil || len(args) != 0 || json.Unmarshal(raw, &cmd) != nil ||
		(cmd.Verb != "devstack-listeners" && cmd.Verb != "devstack-probe") {
		return errors.New("invalid devstack gateway command")
	}
	opts, err := gateway.LocalOptions()
	var result gatewayResult
	if err == nil {
		result.Data, err = gateway.Call(ctx, opts, cmd)
	}
	if err != nil {
		result.Failure = err.Error()
	}
	return env.PrintJSON(result)
}

func hubGateway(ctx context.Context, e devstack.Engine, cmd gateway.Command) (json.RawMessage, error) {
	routing := e.Manifest.Routing
	opts, err := gateway.LocalOptions()
	if err != nil {
		return nil, err
	}
	call := func(ctx context.Context, cmd gateway.Command) (json.RawMessage, error) {
		if routing != nil && routing.Gateway != "" {
			return containerGateway(ctx, e, routing.Gateway, cmd)
		}
		return gateway.Call(ctx, opts, cmd)
	}
	if cmd.Verb != "up" {
		return call(ctx, cmd)
	}
	status := gateway.Command{Verb: "status"}
	if raw, err := call(ctx, status); err == nil {
		if routing != nil && !routing.OwnGateway() || gatewayVersion(raw) == version.Version {
			return raw, nil // the project's own, or one the user runs with their settings: not replaced
		}
		if _, err := call(ctx, gateway.Command{Verb: "down"}); err != nil { // the one from before an update
			return nil, fmt.Errorf("stop the gateway of another gitsi version: %w", err)
		}
		for err == nil && ctx.Err() == nil { // until it lets go of the port
			time.Sleep(100 * time.Millisecond)
			_, err = call(ctx, status)
		}
	}
	if routing != nil && routing.Gateway != "" {
		if err := e.EnsureGateway(ctx); err != nil {
			return nil, fmt.Errorf("start project gateway: %w", err)
		}
	} else if err := portFree(ctx, e, opts.Control); err != nil {
		return nil, err
	} else if err := startHub(ctx); err != nil {
		return nil, err
	}
	err = waitGateway(ctx, nil, func(ctx context.Context) error { _, err := call(ctx, status); return err })
	if err != nil {
		return nil, err
	}
	return call(ctx, status)
}

// gatewayVersion is the gitsi version in a gateway's status: empty for one older than 5.1.0, which does not say it.
func gatewayVersion(status json.RawMessage) string {
	var s struct{ Version string }
	_ = json.Unmarshal(status, &s)
	return s.Version
}

// oldGateway is the warning for a gateway of the project or of the user that runs another gitsi than this one: `gitsi update` does not reach it.
func oldGateway(r *devstack.Routing, status json.RawMessage) string {
	if r == nil || r.OwnGateway() {
		return ""
	}
	running := gatewayVersion(status)
	if running == version.Version {
		return ""
	}
	if running == "" {
		running = "older than 5.1.0"
	}
	if r.Gateway == "" {
		return fmt.Sprintf("the gateway of the hub runs gitsi %s and this machine %s: restart it, or take address out of routing so that gitsi starts and updates it", running, version.Version)
	}
	return fmt.Sprintf("the gateway container %s runs gitsi %s and this machine %s: build its image again and remove the container (up creates it), or take gateway, its compose and address out of routing to use the gitsi of the hub",
		r.Gateway, running, version.Version)
}

// portFree refuses to start the hub's gateway where something else listens, usually the container a project used until now: it would
// fail out of sight, and stopping that container cuts what runs through it, which is for the person to decide.
func portFree(ctx context.Context, e devstack.Engine, control string) error {
	conn, err := (&net.Dialer{Timeout: 2 * time.Second}).DialContext(ctx, "tcp", control)
	if err != nil {
		return nil
	}
	conn.Close()
	_, port, _ := net.SplitHostPort(control)
	args := []string{"docker"}
	if e.DockerContext != "" {
		args = append(args, "--context", e.DockerContext)
	}
	out, _ := e.Run(ctx, e.Source, nil, nil, append(args, "ps", "--filter", "publish="+port, "--format", "{{.Names}}")...)
	if name := strings.TrimSpace(string(out)); name != "" {
		return fmt.Errorf("the container %s holds %s, where the gitsi of the hub has to listen: run `docker stop %s` on the hub (it cuts what is connected through it) and then this command again", name, control, name)
	}
	return fmt.Errorf("another program holds %s, where the gitsi of the hub has to listen: close it and run this command again", control)
}

// startHub starts the hub's gateway on its own: it goes on after the ssh session of the up that needed it.
func startHub(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	binary, err := os.Executable()
	if err != nil {
		return err
	}
	process := procx.Outlive(exec.Command(binary, "gateway", "up"))
	if err := process.Start(); err != nil {
		return err
	}
	return process.Process.Release()
}

func containerGateway(ctx context.Context, e devstack.Engine, container string, cmd gateway.Command) (json.RawMessage, error) {
	base := []string{"docker", "--context", e.DockerContext, "exec", "-i", container}
	if cmd.Verb == "devstack-listeners" || cmd.Verb == "devstack-probe" {
		command, err := json.Marshal(cmd)
		if err != nil {
			return nil, err
		}
		out, err := e.Run(ctx, e.Source, nil, bytes.NewReader(command), append(base, "gitsi", "__devstack_gateway")...)
		if err != nil {
			return nil, err
		}
		var result gatewayResult
		if err := json.Unmarshal(out, &result); err != nil {
			return nil, err
		}
		if result.Failure != "" {
			return nil, errors.New(result.Failure)
		}
		return result.Data, nil
	}
	if cmd.Verb == "edge" && cmd.Action == "trust" {
		const script = "set -eu; f=$(mktemp); trap 'rm -f \"$f\"' EXIT; cat >\"$f\"; gitsi --json gateway edge trust \"$1\" --public-key-file \"$f\""
		return e.Run(ctx, e.Source, nil, strings.NewReader(cmd.PublicKey), append(base, "sh", "-c", script, "trust", cmd.Name)...)
	}
	args := append(base, "gitsi", "--json", "gateway", cmd.Verb)
	for _, part := range []string{cmd.Action, cmd.Name, cmd.Profile} {
		if part != "" && !(cmd.Verb == "check" && part == cmd.Profile) {
			args = append(args, part)
		}
	}
	for _, option := range [][2]string{{"network", cmd.Network}, {"consumer", cmd.Consumer}, {"edge", cmd.Edge}, {"target", cmd.Target}} {
		if option[1] != "" {
			args = append(args, "--"+option[0], option[1])
		}
	}
	if cmd.Port != 0 {
		args = append(args, "--port", strconv.Itoa(cmd.Port))
	}
	if cmd.Revision != 0 {
		args = append(args, "--revision", strconv.FormatUint(cmd.Revision, 10))
	}
	if cmd.EdgeOnly {
		args = append(args, "--edge-only")
	}
	if cmd.Verb == "check" && cmd.Profile != "" {
		args = append(args, "--profile", cmd.Profile)
	}
	return e.Run(ctx, e.Source, nil, nil, args...)
}
