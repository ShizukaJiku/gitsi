package dockercmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/hubop"
	"github.com/ShizukaJiku/gitsi/internal/layout"
	"github.com/ShizukaJiku/gitsi/internal/module"
	"github.com/ShizukaJiku/gitsi/internal/policy"
	"github.com/ShizukaJiku/gitsi/internal/procx"
	"github.com/ShizukaJiku/gitsi/internal/transport"
	"github.com/ShizukaJiku/gitsi/internal/winps"
)

// hubTr is a fake hub whose home is a folder: it serves this module's hub operations in process, as `gitsi __hub` on that hub,
// and "downloads" by copying. It runs no script.
type hubTr struct {
	home string
	ops  *[]string // the operations asked for
}

func (h hubTr) Call(ctx context.Context, _ string, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	cfg := config.Default()
	cfg.Role, cfg.Home = config.RoleHub, h.home
	hub := &module.Env{Config: cfg, Stdout: stdout, Stderr: stderr}
	err := hubop.Serve(ctx, stdin, stdout, stderr, func(name string) (hubop.Handler, error) {
		*h.ops = append(*h.ops, name)
		op, ok := module.IndexHubOps(mod{}.HubOps())[name]
		if !ok {
			return nil, &hubop.Error{Code: hubop.CodeUnknownOp, Message: name}
		}
		return func(ctx context.Context, a json.RawMessage, emit func(hubop.Event)) (any, error) {
			return op.Run(ctx, hub, a, emit)
		}, nil
	})
	return 0, err
}

func (hubTr) Run(context.Context, string) (transport.Result, error) {
	return transport.Result{}, errors.New("2.0: the edge sends the hub no script for docker")
}
func (hubTr) Stream(context.Context, string) (transport.Stream, error) { return nil, nil }
func (hubTr) Forward(context.Context, []transport.Forward) (transport.Tunnel, error) {
	return nil, nil
}
func (hubTr) Fetch(_ context.Context, remote, local string) error {
	b, err := os.ReadFile(filepath.FromSlash(remote))
	if err != nil {
		return err
	}
	return os.WriteFile(local, b, 0o755)
}

func TestDockerCommandEndToEndWithFakes(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows registry")
	}
	user := t.TempDir()
	t.Setenv("USERPROFILE", user)
	t.Setenv("HOME", user)
	t.Setenv("LOCALAPPDATA", filepath.Join(user, "AppData", "Local"))
	hubHome := t.TempDir()
	os.MkdirAll(filepath.Join(hubHome, "docker-cli", "cli-plugins"), 0o755)
	os.WriteFile(filepath.Join(hubHome, "docker-cli", "docker.exe"), []byte("client"), 0o755)
	os.WriteFile(filepath.Join(hubHome, "docker-cli", "cli-plugins", "docker-compose.exe"), []byte("compose"), 0o755)

	key := fmt.Sprintf(`HKCU:\Software\gitsi-test-dockercmd-%d`, os.Getpid())
	t.Cleanup(func() {
		procx.Background(winps.Command(context.Background(), "-NoProfile", "-Command", "Remove-Item -LiteralPath '"+key+"' -Recurse -Force -ErrorAction SilentlyContinue")).Run()
	})
	var calls []string
	m := mod{pathKey: key, run: func(_ context.Context, docker string, args ...string) (string, error) {
		calls = append(calls, filepath.Base(docker)+" "+strings.Join(args, " "))
		if args[0] == "--context" {
			return "29.9.3 (linux)", nil
		}
		return "", nil
	}}
	cfg := config.Default()
	cfg.Hub = config.Hub{Host: "192.0.2.10", User: "user", Alias: "gitsi-hub"}
	cfg.Policy.AllowExec = true
	var out bytes.Buffer
	var ops []string
	env := &module.Env{Stdout: &out, Stderr: &out, Config: cfg, Transport: hubTr{home: hubHome, ops: &ops},
		HubOps: module.IndexHubOps(mod{}.HubOps()),
		LayoutFn: func(context.Context) (layout.Layout, error) {
			return layout.Layout{Home: filepath.ToSlash(hubHome), Binary: "C:/hub/gitsi.exe"}, nil
		}}

	if err := m.cmd(context.Background(), env, nil); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	if strings.Join(ops, ",") != "docker.client-hashes" {
		t.Fatalf("the edge asks the hub's gitsi for the hashes: %v", ops)
	}
	clientDir := filepath.Join(user, "AppData", "Local", "gitsi", "docker", "docker-cli")
	if b, _ := os.ReadFile(filepath.Join(clientDir, "docker.exe")); string(b) != "client" {
		t.Fatalf("docker.exe must end up in %s", clientDir)
	}
	if b, _ := os.ReadFile(filepath.Join(user, ".docker", "cli-plugins", "docker-compose.exe")); string(b) != "compose" {
		t.Fatal("compose must end up in ~/.docker/cli-plugins")
	}
	s := out.String()
	for _, want := range []string{"Account PATH: added", "Context: gitsi-hub -> ssh://gitsi-hub (active). Hub engine: 29.9.3 (linux)", "open a new one"} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %q:\n%s", want, s)
		}
	}
	if !strings.Contains(strings.Join(calls, "\n"), "docker.exe context use gitsi-hub") {
		t.Fatalf("%v", calls)
	}

	// second time: everything up to date and the PATH was already there
	out.Reset()
	if err := m.cmd(context.Background(), env, nil); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "docker.exe: up to date") || !strings.Contains(out.String(), "Account PATH: already included") {
		t.Fatalf("%s", out.String())
	}
}

func TestDockerDeclaresExecPolicyAndEdgeRole(t *testing.T) {
	c := mod{}.Commands()[0]
	if c.Feature != policy.Exec || c.Roles != module.Edge || !c.NeedsHub {
		t.Fatalf("%+v", c)
	}
	if op := (mod{}).HubOps()[0]; op.Name != "docker.client-hashes" || op.Feature != policy.Exec {
		t.Fatalf("the hub operation needs exec, as the command does: %+v", op)
	}
}

// A hub that never published the client answers that every piece is missing, and the edge says how to publish it.
func TestDockerAgainstAHubWithoutTheClient(t *testing.T) {
	cfg := config.Default()
	cfg.Policy.AllowExec = true
	var out bytes.Buffer
	var ops []string
	hubHome := t.TempDir()
	env := &module.Env{Stdout: &out, Stderr: &out, Config: cfg, Transport: hubTr{home: hubHome, ops: &ops},
		HubOps: module.IndexHubOps(mod{}.HubOps()),
		LayoutFn: func(context.Context) (layout.Layout, error) {
			return layout.Layout{Home: filepath.ToSlash(hubHome), Binary: "C:/hub/gitsi.exe"}, nil
		}}
	err := mod{}.cmd(context.Background(), env, nil)
	if err == nil || !strings.Contains(err.Error(), "gitsi update -publish") || len(ops) != 1 {
		t.Fatalf("%v %v", err, ops)
	}

	cfg.Policy.AllowExec = false
	ops = nil
	if err := (mod{}).cmd(context.Background(), env, nil); err == nil || len(ops) != 0 {
		t.Fatalf("without exec the edge does not ask the hub: %v %v", err, ops)
	}
}
