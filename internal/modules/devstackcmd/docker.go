package devstackcmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/devstack"
	"github.com/ShizukaJiku/gitsi/internal/dockercli"
	"github.com/ShizukaJiku/gitsi/internal/module"
	"github.com/ShizukaJiku/gitsi/internal/policy"
	"github.com/ShizukaJiku/gitsi/internal/transport"
)

func prepareDocker(ctx context.Context, env *module.Env) (devstack.Runner, string, error) {
	if err := policy.Check(env.Config.Policy, policy.Exec); err != nil {
		return nil, "", err
	}
	fetch, ok := env.Transport.(transport.Fetcher)
	if !ok {
		return nil, "", errors.New("this transport cannot download the hub's Docker client")
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	lay, err := env.HubLayout(ctx)
	if err != nil {
		return nil, "", err
	}
	cache, err := os.UserCacheDir()
	if err != nil {
		return nil, "", err
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, "", err
	}
	clientDir := filepath.Join(cache, "gitsi", "docker", dockercli.Dir)
	contextDir := filepath.Join(home, ".docker")
	var remote map[string]dockercli.Remote // the docker module declares the operation; devstack calls it by name
	if err := env.CallHub(ctx, dockercli.HashesOp, nil, &remote, nil); err != nil {
		return nil, "", err
	}
	if _, err := dockercli.Sync(ctx, lay.Home, clientDir, contextDir, remote, fetch.Fetch); err != nil {
		return nil, "", fmt.Errorf("install the verified Docker client from the hub: %w", err)
	}
	binary := filepath.Join(clientDir, "docker.exe")
	if _, err := devstack.Exec(ctx, clientDir, nil, nil, binary, "compose", "version"); err != nil {
		return nil, "", errors.New("the hub did not publish a usable Docker Compose plugin")
	}
	if err := dockercli.EnsureContext(ctx, dockercli.ExecRunner, binary, env.Config.Hub.HostAlias()); err != nil {
		return nil, "", err
	}
	_ = policy.Audit(env.Config.Policy, "devstack.docker", "context="+dockercli.ContextName)
	run := func(ctx context.Context, dir string, vars map[string]string, in io.Reader, args ...string) ([]byte, error) {
		if len(args) > 0 && args[0] == "docker" {
			args = slices.Clone(args)
			args[0] = binary
			if len(args) > 1 && args[1] == "compose" {
				args = slices.Insert(args, 1, "--context", dockercli.ContextName)
			}
		}
		return devstack.Exec(ctx, dir, vars, in, args...)
	}
	return run, dockercli.ContextName, nil
}
