package devstackcmd

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/devstack"
	"github.com/ShizukaJiku/gitsi/internal/gateway"
	"github.com/ShizukaJiku/gitsi/internal/hubop"
)

// connect opens destinations for what already runs: without it, it says so, and it never asks the hub to change anything.
func TestConnectNeedsSomethingRunning(t *testing.T) {
	engine := devstack.Engine{Env: "dev", Manifest: devstack.Manifest{Project: "shop", Environments: map[string]devstack.Environment{"dev": {}}}}
	for want, state := range map[string]devstack.State{
		"nothing runs with --env dev":     {},
		"start it with gitsi devstack up": {Applied: &devstack.Plan{Environment: "local"}},
		"uses a destination of this edge": {Applied: &devstack.Plan{Environment: "dev", Components: []devstack.Planned{{Name: "api", Kind: "service"}}}},
	} {
		hub := &hubFake{ops: map[string]hubop.Handler{"devstack.status": answer(state)}}
		env, _, _ := edgeEnv(hub)
		err := (mod{}).distributed(t.Context(), env, "connect", "", "0123456789abcdef", engine, nil, false, fixMode{}, updateMode{}, false, false, false)
		if err == nil || !strings.Contains(err.Error(), want) || !slices.Equal(hub.calls, []string{"devstack.status"}) {
			t.Errorf("%q: %v, calls %v", want, err, hub.calls)
		}
	}
}

// Once open, it says which destinations what runs does not use yet, and stays only when this process holds them.
func TestConnectedReportsAndHolds(t *testing.T) {
	state := devstack.State{Destinations: map[string]string{"db": "served by laptop since 10:00", "mq": "no edge serves it (expected from laptop)"}}
	hub := &hubFake{ops: map[string]hubop.Handler{"devstack.status": answer(state)}}
	env, out, errb := edgeEnv(hub)
	req := request{Project: "shop", Environment: "dev"}
	if err := connected(t.Context(), env, req, edgeGateway{}); err != nil || !strings.Contains(out.String(), "already open") {
		t.Fatalf("%v %s", err, out)
	}
	if !strings.Contains(errb.String(), "changed: mq.") {
		t.Fatalf("the destination that changed: %s", errb)
	}
	lost := errors.New("the gateway ended")
	watch := make(chan error, 1)
	watch <- lost
	edge := edgeGateway{watch: watch, candidates: map[string]*gateway.DevstackListener{"db": {}},
		call: func(context.Context, gateway.Command) (json.RawMessage, error) { return nil, errors.New("unused") }}
	out.Reset()
	if err := connected(t.Context(), env, req, edge); !errors.Is(err, lost) || !strings.Contains(out.String(), "1 destinations open for shop (dev)") {
		t.Fatalf("%v %s", err, out)
	}
}
