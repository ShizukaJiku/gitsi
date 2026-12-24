package remote

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/hubop"
	"github.com/ShizukaJiku/gitsi/internal/module"
	"github.com/ShizukaJiku/gitsi/internal/policy"
	"github.com/ShizukaJiku/gitsi/internal/transport"
)

func run(ctx context.Context, env *module.Env, args []string) error {
	return runWith(ctx, env, args, nil)
}

type fakeEx struct {
	cmd  string
	code int
	err  error
}

func (f *fakeEx) Run(context.Context, string) (transport.Result, error) {
	return transport.Result{}, nil
}
func (f *fakeEx) Stream(context.Context, string) (transport.Stream, error) { return nil, nil }
func (f *fakeEx) Forward(context.Context, []transport.Forward) (transport.Tunnel, error) {
	return nil, nil
}
func (f *fakeEx) Exec(_ context.Context, c string, out, _ io.Writer) (int, error) {
	f.cmd = c
	out.Write([]byte("live output\n"))
	return f.code, f.err
}

func env(t *testing.T, tr transport.Transport) (*module.Env, *bytes.Buffer) {
	t.Setenv("USERPROFILE", t.TempDir())
	t.Setenv("HOME", t.TempDir())
	var out bytes.Buffer
	return &module.Env{Stdout: &out, Stderr: &out, Config: config.Default(), Transport: overHub(tr),
		HubOps: module.IndexHubOps(hubOps())}, &out
}

// overHub lets a fake transport answer hub operations: they are served in process, and the hub's scripts run through the
// fake's Run, as the hub's own PowerShell would run them. A fake with Exec keeps it.
func overHub(tr transport.Transport) transport.Transport {
	if tr == nil {
		return nil
	}
	h := hubOver{tr}
	if _, ok := tr.(transport.Executor); ok {
		return hubOverEx{h}
	}
	return h
}

type hubOver struct{ transport.Transport }

type hubOverEx struct{ hubOver }

func (h hubOverEx) Exec(ctx context.Context, c string, stdout, stderr io.Writer) (int, error) {
	return h.Transport.(transport.Executor).Exec(ctx, c, stdout, stderr)
}

// hubEnvFor is the hub side of an edge test environment: same home, role hub.
func hubEnvFor(*module.Env) *module.Env {
	cfg := config.Default()
	cfg.Role = config.RoleHub
	return &module.Env{Config: cfg, Stdout: io.Discard, Stderr: io.Discard}
}

func (h hubOver) Call(ctx context.Context, _ string, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	ps := func(ctx context.Context, script string) (string, error) {
		r, err := h.Run(ctx, script)
		if err == nil && r.ExitCode != 0 {
			err = fmt.Errorf("exit code %d: %s", r.ExitCode, r.Stderr)
		}
		return r.Stdout, err
	}
	send := func(ctx context.Context, bin, target, _ string) (string, error) {
		return ps(ctx, "'"+bin+"' send $p '"+target+"'")
	}
	list := func(ctx context.Context, env *module.Env) ([]Job, error) {
		return legacyListForTest(ctx, env, ps)
	}
	ops := module.IndexHubOps(append(legacyOpsForTest(ps), runOps(list, send)...))
	hub := hubEnvFor(nil)
	if dir, err := hubJobsDir(ctx, hub); err == nil { // a hub in use has its jobs folder
		_ = os.MkdirAll(filepath.FromSlash(dir), 0o755)
	}
	err := hubop.Serve(ctx, stdin, stdout, stderr, func(name string) (hubop.Handler, error) {
		op, ok := ops[name]
		if !ok {
			return nil, &hubop.Error{Code: hubop.CodeUnknownOp, Message: name}
		}
		return func(ctx context.Context, a json.RawMessage, emit func(hubop.Event)) (any, error) {
			return op.Run(ctx, hub, a, emit)
		}, nil
	})
	return 0, err
}

func TestRunWrapsCommandAndStreamsOutput(t *testing.T) {
	f := &fakeEx{}
	e, out := env(t, f)
	if err := run(context.Background(), e, []string{"-cwd", "C:/Users/user/app", "docker", "compose", "up", "-d"}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Set-Location -ErrorAction Stop -LiteralPath 'C:/Users/user/app'", "docker compose up -d", "$LASTEXITCODE"} {
		if !strings.Contains(f.cmd, want) {
			t.Errorf("missing %q in %q", want, f.cmd)
		}
	}
	if !strings.Contains(out.String(), "live output") {
		t.Fatal("the remote output must reach stdout")
	}
}

func TestRunPropagatesExitCode(t *testing.T) {
	e, _ := env(t, &fakeEx{code: 7})
	err := run(context.Background(), e, []string{"exit", "7"})
	var xe *module.ExitError
	if !errors.As(err, &xe) || xe.Code != 7 {
		t.Fatalf("%v", err)
	}
}

func TestRunValidation(t *testing.T) {
	e, _ := env(t, &fakeEx{})
	if err := run(context.Background(), e, nil); err == nil {
		t.Error("without a command")
	}
	if err := run(context.Background(), e, []string{"-cwd", "C:/x'; calc; '", "ls"}); err == nil {
		t.Error("a cwd with quotes must not reach the remote shell")
	}
	e2, _ := env(t, &fakeEx{err: errors.New("ssh broken")})
	if err := run(context.Background(), e2, []string{"ls"}); err == nil || !strings.Contains(err.Error(), "ssh") {
		t.Errorf("%v", err)
	}
}

func TestRunDeclaresExecPolicy(t *testing.T) {
	for _, c := range New(nil, nil).Commands() {
		if c.Name == "run" && (c.Feature != policy.Exec || !c.NeedsHub || c.Roles != module.Edge) {
			t.Fatalf("%+v", c)
		}
	}
}

func TestAuditDoesNotRecordArguments(t *testing.T) {
	f := &fakeEx{}
	e, _ := env(t, f)
	e.Config.Policy.Audit = true
	if err := run(context.Background(), e, []string{"curl", "-H", "Authorization: Bearer SECRET", "http://x"}); err != nil {
		t.Fatal(err)
	}
	home, _ := config.Path()
	b, _ := readAll(home[:len(home)-len("config.json")] + "audit.log")
	if !strings.Contains(b, "exe=curl") || strings.Contains(b, "SECRET") {
		t.Fatalf("the audit only records the program, not the arguments: %q", b)
	}
}

func readAll(p string) (string, error) {
	b, err := os.ReadFile(p)
	return string(b), err
}

// A Windows hub accepts both separators, so a path copied from Explorer works as is (#50).
func TestRunAcceptsWindowsBackslashes(t *testing.T) {
	f := &fakeEx{}
	e, _ := env(t, f)
	if err := run(context.Background(), e, []string{"-cwd", `C:\Users\user\app`, "ls"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(f.cmd, "Set-Location -ErrorAction Stop -LiteralPath 'C:/Users/user/app'") {
		t.Fatalf("%q", f.cmd)
	}
	if got, err := hubCwd("linux", `/srv/a\b`); err == nil || !strings.Contains(err.Error(), "/") {
		t.Fatalf("a Unix hub must explain the separator: %q %v", got, err)
	}
}
