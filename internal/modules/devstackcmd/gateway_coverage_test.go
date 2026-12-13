package devstackcmd

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/devstack"
	"github.com/ShizukaJiku/gitsi/internal/gateway"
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
