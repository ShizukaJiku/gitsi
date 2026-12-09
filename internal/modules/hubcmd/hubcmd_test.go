package hubcmd

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/hubop"
	"github.com/ShizukaJiku/gitsi/internal/module"
)

// __hub always answers the contract: an operation on a hub, and "forbidden" or "unknown-op" otherwise, never running anything.
func TestHubServesOnlyOnAHubAndOnlyDeclaredOperations(t *testing.T) {
	ran := 0
	m := New([]module.HubOp{{Name: "x.echo", Run: func(_ context.Context, _ *module.Env, args json.RawMessage, _ func(hubop.Event)) (any, error) {
		ran++
		var a struct{ Say string }
		return a.Say, hubop.Args(args, &a)
	}}}).(mod)
	call := func(role config.Role, request string) hubop.Response {
		t.Helper()
		cfg := config.Default()
		cfg.Role = role
		var out, errb bytes.Buffer
		env := &module.Env{Config: cfg, Stdin: strings.NewReader(request), Stdout: &out, Stderr: &errb}
		if err := m.run(context.Background(), env, nil); err != nil {
			t.Fatal(err)
		}
		var r hubop.Response
		if err := json.Unmarshal(out.Bytes(), &r); err != nil {
			t.Fatalf("%v: %q", err, out.String())
		}
		return r
	}
	if r := call(config.RoleEdge, `{"v":1,"op":"x.echo"}`); r.OK || r.Error.Code != hubop.CodeForbidden || ran != 0 {
		t.Fatalf("an edge must refuse: %+v", r)
	}
	if r := call(config.RoleHub, `{"v":1,"op":"x.rm"}`); r.OK || r.Error.Code != hubop.CodeUnknownOp {
		t.Fatalf("%+v", r)
	}
	if r := call(config.RoleHub, `{"v":1,"op":"x.echo","args":{"say":"hi"}}`); !r.OK || string(r.Result) != `"hi"` || ran != 1 {
		t.Fatalf("%+v", r)
	}
}

func TestTwoOperationsWithOneNameArePanics(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("a duplicate must not go unnoticed")
		}
	}()
	op := module.HubOp{Name: "x.a", Run: func(context.Context, *module.Env, json.RawMessage, func(hubop.Event)) (any, error) { return nil, nil }}
	New([]module.HubOp{op, op})
}
