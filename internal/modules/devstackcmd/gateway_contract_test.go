package devstackcmd

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/devstack"
	"github.com/ShizukaJiku/gitsi/internal/gateway"
	"github.com/ShizukaJiku/gitsi/internal/hubop"
)

func TestConnectGatewayStopsWhenHubRefusesPairedKey(t *testing.T) {
	identity := filepath.Join(t.TempDir(), "key")
	const publicKey = "ssh-ed25519 Zml4dHVyZQ edge\n"
	if err := os.WriteFile(identity+".pub", []byte(publicKey), 0o600); err != nil {
		t.Fatal(err)
	}
	var commands []gateway.Command
	hub := &hubFake{ops: map[string]hubop.Handler{
		"devstack.gateway": func(_ context.Context, raw json.RawMessage, _ func(hubop.Event)) (any, error) {
			var req request
			if err := json.Unmarshal(raw, &req); err != nil {
				return nil, err
			}
			commands = append(commands, req.Command)
			if req.Project != "shop" || req.Environment != "dev" {
				t.Fatalf("gateway request %+v", req)
			}
			switch req.Command.Action {
			case "show":
				return nil, errors.New("unknown edge")
			case "trust":
				return nil, errors.New("paired identity refused")
			}
			return map[string]bool{"ready": true}, nil
		},
	}}
	env, _, _ := edgeEnv(hub)
	env.Config.Hub.KeyFile = identity
	e := devstack.Engine{Manifest: devstack.Manifest{Project: "shop"}, Env: "dev"}
	session, err := connectGateway(t.Context(), t.Context(), env, e, devstack.Plan{}, request{Project: "shop", Environment: "dev"})
	if err == nil || !strings.Contains(err.Error(), "paired identity refused") || session.watch != nil || session.call != nil {
		t.Fatalf("session %+v, error %v", session, err)
	}
	if !slices.Equal(hub.calls, []string{"devstack.gateway", "devstack.gateway", "devstack.gateway"}) ||
		len(commands) != 3 || commands[0].Verb != "up" || commands[1].Action != "show" ||
		commands[2].Action != "trust" || commands[1].Name != commands[2].Name ||
		!strings.HasPrefix(commands[2].Name, "ds-") || commands[2].PublicKey != publicKey {
		t.Fatalf("unexpected hub calls %+v", commands)
	}
}

func TestConnectGatewayChecksProviderBeforeDialingHub(t *testing.T) {
	hub := &hubFake{}
	env, _, _ := edgeEnv(hub)
	e := devstack.Engine{Env: "dev", Manifest: devstack.Manifest{
		Project: "shop",
		Environments: map[string]devstack.Environment{"dev": {
			Targets: map[string]devstack.Target{"db": {Provider: "test-missing-provider"}},
		}},
	}}
	plan := devstack.Plan{Components: []devstack.Planned{{Name: "db", Kind: "remote"}}}
	if _, err := connectGateway(t.Context(), t.Context(), env, e, plan, request{}); err == nil ||
		!strings.Contains(err.Error(), "db: this edge has no provider") || len(hub.calls) != 0 {
		t.Fatalf("connect returned %v, calls %v", err, hub.calls)
	}
}

func TestPrepareGatewayTargetsProbesOnlyTheAdvertisedRevision(t *testing.T) {
	key := gateway.DevstackListenerName("shop", "db")
	const edgeID = "ds-fixture"
	const address = "127.0.0.1:5432"
	target := destination{
		component: "db", name: key, address: address,
		spec: devstack.Target{Port: 9200, Network: "private", Protocol: "TLS"},
	}
	for _, tc := range []struct {
		name        string
		revision    uint64
		showAddress string
		connected   bool
		probeErr    error
		showErr     error
		wantErr     string
		wantHub     []string
	}{
		{name: "ready", revision: 3, showAddress: address, connected: true, wantHub: []string{"edge", "devstack-probe"}},
		{name: "target changed", revision: 3, showAddress: "127.0.0.1:1", wantErr: "candidate changed"},
		{name: "edge offline", revision: 3, showAddress: address, wantErr: "has not connected", wantHub: []string{"edge"}},
		{name: "hub query failed", revision: 3, showAddress: address, showErr: errors.New("docker exec failed"), wantErr: "for this edge: docker exec failed", wantHub: []string{"edge"}},
		{name: "newer revision omitted", revision: 2, showAddress: address, connected: true, wantErr: "revision is not offered", wantHub: []string{"edge"}},
		{name: "probe failed", revision: 3, showAddress: address, connected: true, probeErr: errors.New("unreachable"), wantErr: "private TLS gateway check failed", wantHub: []string{"edge", "devstack-probe"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var edgeCalls, hubCalls []string
			edge := func(_ context.Context, cmd gateway.Command) (json.RawMessage, error) {
				if cmd.Verb == "status" { // only asked to explain why the hub does not see the edge
					return json.RawMessage(`{"connected":false}`), nil
				}
				edgeCalls = append(edgeCalls, cmd.Verb)
				switch cmd.Verb {
				case "devstack-targets":
					if len(cmd.Targets) != 1 || cmd.Targets[key] != address {
						t.Fatalf("published targets %v", cmd.Targets)
					}
					return nil, nil
				case "target":
					if cmd.Action != "show" || cmd.Name != key {
						t.Fatalf("unexpected target query %+v", cmd)
					}
					status := targetStatus{Revision: 3}
					status.Target.Address, status.Target.Consumer = tc.showAddress, key
					return json.Marshal(status)
				default:
					t.Fatalf("unexpected edge call %+v", cmd)
					return nil, nil
				}
			}
			hub := func(_ context.Context, cmd gateway.Command) (json.RawMessage, error) {
				hubCalls = append(hubCalls, cmd.Verb)
				switch cmd.Verb {
				case "edge":
					if cmd.Action != "show" || cmd.Name != edgeID {
						t.Fatalf("unexpected edge query %+v", cmd)
					}
					if tc.showErr != nil {
						return nil, tc.showErr
					}
					return json.Marshal(map[string]any{
						"connected": tc.connected,
						"targets":   map[string]any{key: map[string][]uint64{"revisions": {tc.revision}}},
					})
				case "devstack-probe":
					if cmd.Name != key || cmd.Edge != edgeID || cmd.Revision != 3 {
						t.Fatalf("incorrect probe %+v", cmd)
					}
					return nil, tc.probeErr
				default:
					t.Fatalf("unexpected hub call %+v", cmd)
					return nil, nil
				}
			}
			ended := make(chan error, 1)
			ended <- errors.New("fixture gateway stopped")
			got, err := prepareGatewayTargets(t.Context(), edge, hub, ended, edgeID, []destination{target})
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("prepare returned %v, want %q", err, tc.wantErr)
				}
			} else {
				want := gateway.DevstackListener{Port: 9200, Network: "private", Edge: edgeID, Revision: 3}
				if err != nil || got[key] == nil || *got[key] != want {
					t.Fatalf("candidate %+v, error %v", got[key], err)
				}
			}
			if !slices.Equal(edgeCalls, []string{"devstack-targets", "target"}) || !slices.Equal(hubCalls, tc.wantHub) {
				t.Fatalf("edge calls %v, hub calls %v", edgeCalls, hubCalls)
			}
		})
	}
}
