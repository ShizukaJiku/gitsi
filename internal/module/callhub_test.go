package module

import (
	"context"
	"encoding/json"
	"io"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/fault"
	"github.com/ShizukaJiku/gitsi/internal/hubop"
	"github.com/ShizukaJiku/gitsi/internal/layout"
	"github.com/ShizukaJiku/gitsi/internal/policy"
	"github.com/ShizukaJiku/gitsi/internal/transport"
)

// countingHub records whether ssh would have run.
type countingHub struct {
	transport.Transport
	calls int
}

func (h *countingHub) Call(_ context.Context, _ string, _ io.Reader, stdout, _ io.Writer) (int, error) {
	h.calls++
	io.WriteString(stdout, `{"v":1,"ok":true,"result":"done"}`)
	return 0, nil
}

// The edge's policy guards every hub operation, whatever the command declares: an operation that needs a disabled feature
// never reaches ssh, and neither does one no module declares.
func TestCallHubChecksTheEdgesPolicyBeforeSSH(t *testing.T) {
	run := func(context.Context, *Env, json.RawMessage, func(hubop.Event)) (any, error) { return nil, nil }
	hub := &countingHub{}
	env := envFor(config.RoleEdge)
	env.Transport = hub
	env.LayoutFn = func(context.Context) (layout.Layout, error) {
		return layout.Layout{Binary: "C:/h/.gitsi/gitsi.exe"}, nil
	}
	env.HubOps = IndexHubOps([]HubOp{{Name: "jobs.list", Feature: policy.Exec, Run: run}, {Name: "repo.list", Run: run}})

	if fe, ok := fault.As(env.CallHub(context.Background(), "jobs.list", nil, nil, nil)); !ok || fe.Kind != fault.FeatureOff || hub.calls != 0 {
		t.Fatalf("a disabled feature must stop before ssh: %v, calls %d", fe, hub.calls)
	}
	if err := env.CallHub(context.Background(), "x.undeclared", nil, nil, nil); err == nil || hub.calls != 0 {
		t.Fatalf("an undeclared operation must stop before ssh: %v", err)
	}
	env.Config.Policy.AllowExec = true
	var got string
	if err := env.CallHub(context.Background(), "jobs.list", nil, &got, nil); err != nil || got != "done" || hub.calls != 1 {
		t.Fatalf("%v %q %d", err, got, hub.calls)
	}
	if err := env.CallHub(context.Background(), "repo.list", nil, nil, nil); err != nil || hub.calls != 2 {
		t.Fatalf("an operation without a feature needs none: %v", err)
	}
}
