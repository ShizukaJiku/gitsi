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
