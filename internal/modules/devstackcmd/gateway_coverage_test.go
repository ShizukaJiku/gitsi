package devstackcmd

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/devstack"
	"github.com/ShizukaJiku/gitsi/internal/gateway"
	"github.com/ShizukaJiku/gitsi/internal/hubop"
	"github.com/ShizukaJiku/gitsi/internal/module"
)

func TestGatewayHelpers(t *testing.T) {
	if hasRemote(nil) || hasRemote(&devstack.Plan{}) || !hasRemote(&devstack.Plan{Components: []devstack.Planned{{Kind: "remote"}}}) {
		t.Fatal("hasRemote did not classify plans")
	}
	for _, verb := range []string{"plan", "check", "stop", "recover"} {
		if remoteLabel(verb) == "" {
			t.Errorf("no label for %s", verb)
		}
	}
	if remoteLabel("routes") != "" {
		t.Fatal("unexpected progress label")
	}
	if err := waitGateway(t.Context(), nil, func(context.Context) error { return nil }); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	done <- errors.New("gateway stopped")
	if err := waitGateway(t.Context(), done, func(context.Context) error { return errors.New("not ready") }); err == nil || !strings.Contains(err.Error(), "gateway stopped") {
		t.Fatalf("stopped gateway error=%v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := waitGateway(ctx, nil, func(context.Context) error { return errors.New("still down") }); err == nil {
		t.Fatal("canceled wait succeeded")
	}
	env := &module.Env{Config: config.Default()}
	if _, err := providerHandler(env, "missing"); err == nil {
		t.Fatal("missing provider accepted")
	}
	if h, err := providerHandler(env, "azd-token"); err != nil || h == nil {
		t.Fatalf("built-in provider=%v,%v", h, err)
	}
	env.Config.Providers = map[string][]string{"go": {"go", "version"}}
	if h, err := providerHandler(env, "go"); err != nil || h == nil {
		t.Fatalf("command provider=%v,%v", h, err)
	}
	if _, err := providerHandler(env, "missing"); err == nil {
		t.Fatal("unconfigured provider accepted")
	}
}

func TestReconcileCatalog(t *testing.T) {
	t.Setenv("GITSI_GATEWAY_DIR", t.TempDir())
	run := func(raw string, runErr error) bool {
		return reconcileCatalog(t.Context(), "sample", func(_ context.Context, cmd gateway.Command) (json.RawMessage, error) {
			if runErr != nil {
				return nil, runErr
			}
			if cmd.Verb == "devstack-targets" {
				return nil, nil
			}
			return json.RawMessage(raw), nil
		})
	}
	if !run(`{"Offered":{},"Idle":[]}`, nil) {
		t.Fatal("empty catalog not retired")
	}
	if !run(`{"Offered":{"ds-api":{"Consumer":"ds-api","Revisions":[3]}},"Idle":["ds-api"]}`, nil) {
		t.Fatal("idle managed target not retired")
	}
	if run(`{"Offered":{"ds-api":{"Consumer":"ds-api","Revisions":[3]}},"Idle":[]}`, nil) {
		t.Fatal("active managed target retired")
	}
	if run("bad", nil) || run("", errors.New("offline")) {
		t.Fatal("catalog failure treated as retired")
	}
}

func TestContainerGateway(t *testing.T) {
	run := func(raw string, runErr error, cmd gateway.Command) (json.RawMessage, error) {
		e := devstack.Engine{Run: func(_ context.Context, _ string, _ map[string]string, _ io.Reader, args ...string) ([]byte, error) {
			return []byte(raw), runErr
		}}
		return containerGateway(t.Context(), e, "gateway", cmd)
	}
	got, err := run(`{"Data":{"ok":true}}`, nil, gateway.Command{Verb: "devstack-probe"})
	if err != nil || string(got) != `{"ok":true}` {
		t.Fatalf("probe=%s,%v", got, err)
	}
	if _, err := run(`not-json`, nil, gateway.Command{Verb: "devstack-listeners"}); err == nil {
		t.Fatal("invalid response accepted")
	}
	if _, err := run(`{"Failure":"not ready"}`, nil, gateway.Command{Verb: "devstack-probe"}); err == nil {
		t.Fatal("gateway failure ignored")
	}
	if _, err := run("", errors.New("docker failed"), gateway.Command{Verb: "status"}); err == nil {
		t.Fatal("docker error ignored")
	}
	if _, err := run("ok", nil, gateway.Command{Verb: "status", Action: "show", Name: "edge", Network: "private", Port: 443, Revision: 2, EdgeOnly: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := run("ok", nil, gateway.Command{Verb: "edge", Action: "trust", Name: "edge", PublicKey: "ssh-ed25519 abc"}); err != nil {
		t.Fatal(err)
	}
}

func TestHubRunWithoutRegisteredSource(t *testing.T) {
	t.Setenv("GITSI_DEVSTACK_HOME", t.TempDir())
	t.Setenv("DOCKER_CONFIG", t.TempDir())
	cfg := config.Default()
	cfg.Role = config.RoleHub
	env := &module.Env{Config: cfg}
	raw, _ := json.Marshal(request{Project: "sample", Environment: "local"})
	got, err := hubRun(t.Context(), env, "status", raw, func(hubop.Event) {})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := got.(devstack.State); !ok {
		t.Fatalf("status reply type %T", got)
	}
	got, err = hubRun(t.Context(), env, "stop", raw, func(hubop.Event) {})
	if err != nil {
		t.Fatalf("stop with nothing applied: %v", err)
	}
	if _, ok := got.(devstack.State); !ok {
		t.Fatalf("stop reply type %T", got)
	}
	if _, err := hubRun(t.Context(), env, "routes", raw, func(hubop.Event) {}); err == nil || !strings.Contains(err.Error(), "nothing is applied") {
		t.Fatalf("routes error=%v", err)
	}
}

func TestGatewayControlSupervisionAndObservation(t *testing.T) {
	t.Setenv("GITSI_GATEWAY_DIR", t.TempDir())
	release, err := edgeSelectionLock("sample")
	if err != nil {
		t.Fatal(err)
	}
	release()
	unlock, err := waitEdgeSelectionLock(t.Context(), "sample")
	if err != nil {
		t.Fatal(err)
	}
	unlock()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	env := &module.Env{Quiet: true}
	if err := supervise(ctx, env, "sample", edgeGateway{}); err != nil {
		t.Fatalf("supervise canceled: %v", err)
	}
	stdout := new(strings.Builder)
	bad := &module.Env{Stdin: strings.NewReader("{}"), Stdout: stdout}
	if err := gatewayControl(t.Context(), bad, nil); err == nil {
		t.Fatal("unsupported gateway command accepted")
	}
	good := &module.Env{Stdin: strings.NewReader(`{"verb":"devstack-listeners"}`), Stdout: stdout}
	if err := gatewayControl(t.Context(), good, nil); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stdout.String(), "Failure") {
		t.Fatalf("gateway call failure missing from response: %s", stdout.String())
	}
	e := devstack.Engine{Manifest: devstack.Manifest{Routing: &devstack.Routing{Gateway: "container"}}, Run: func(_ context.Context, _ string, _ map[string]string, _ io.Reader, args ...string) ([]byte, error) {
		return []byte("ok"), nil
	}}
	if got, err := hubGateway(t.Context(), e, gateway.Command{Verb: "status"}); err != nil || string(got) != "ok" {
		t.Fatalf("container hub gateway=%s,%v", got, err)
	}
	if _, err := hubGateway(t.Context(), devstack.Engine{}, gateway.Command{Verb: "status"}); err == nil {
		t.Fatal("missing local gateway unexpectedly responded")
	}
	source := t.TempDir()
	e = devstack.Engine{Source: source, Manifest: devstack.Manifest{}, Run: func(_ context.Context, _ string, _ map[string]string, _ io.Reader, args ...string) ([]byte, error) {
		return nil, errors.New("unused")
	}}
	observed := observeGateway(t.Context(), e, devstack.State{Applied: &devstack.Plan{Components: []devstack.Planned{{Name: "db", Kind: "remote"}}}})
	if observed["db"] != "hub gateway unavailable" {
		t.Fatalf("observation=%v", observed)
	}
}

func TestConnectGatewayRejectsInvalidProviderAndIdentityBeforeDialing(t *testing.T) {
	ctx := t.Context()
	env := &module.Env{Config: config.Default()}
	e := devstack.Engine{Env: "local", Manifest: devstack.Manifest{
		Project: "shop",
		Environments: map[string]devstack.Environment{"local": {Targets: map[string]devstack.Target{
			"database": {AddressVar: "DB_ADDR", Provider: "fixture"},
		}}},
	}}
	p := devstack.Plan{Components: []devstack.Planned{{Name: "database", Kind: "remote"}}}
	if _, err := connectGateway(ctx, ctx, env, e, p, request{}); err == nil || !strings.Contains(err.Error(), "no provider") {
		t.Fatalf("unconfigured provider = %v", err)
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	env.Config.Providers = map[string][]string{"fixture": {executable}}
	e.EdgeValues = map[string]string{"DB_ADDR": "bad-address"}
	if _, err := connectGateway(ctx, ctx, env, e, p, request{}); err == nil || !strings.Contains(err.Error(), "valid host:port") {
		t.Fatalf("invalid provider address = %v", err)
	}
	e.EdgeValues["DB_ADDR"] = "127.0.0.1:5432"
	if _, err := connectGateway(ctx, ctx, env, e, p, request{}); err == nil || !strings.Contains(err.Error(), "paired SSH identity file") {
		t.Fatalf("missing identity = %v", err)
	}
	identity := filepath.Join(t.TempDir(), "id_ed25519")
	env.Config.Hub.KeyFile = identity
	if _, err := connectGateway(ctx, ctx, env, e, p, request{}); err == nil || !strings.Contains(err.Error(), "public key file is unavailable") {
		t.Fatalf("missing public key = %v", err)
	}
	if err := os.WriteFile(identity+".pub", []byte("ssh-ed25519"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := connectGateway(ctx, ctx, env, e, p, request{}); err == nil || !strings.Contains(err.Error(), "invalid paired SSH public key") {
		t.Fatalf("malformed public key = %v", err)
	}
}
