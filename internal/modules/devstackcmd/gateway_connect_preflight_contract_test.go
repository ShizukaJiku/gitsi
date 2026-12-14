package devstackcmd

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/devstack"
	"github.com/ShizukaJiku/gitsi/internal/gateway"
	"github.com/ShizukaJiku/gitsi/internal/hubop"
)

func TestConnectGatewayValidatesLocalOptionsAfterPairing(t *testing.T) {
	t.Setenv("GITSI_GATEWAY_CONTROL", "not-a-loopback-address")
	identity := filepath.Join(t.TempDir(), "paired-key")
	if err := os.WriteFile(identity+".pub", []byte("ssh-ed25519 Zml4dHVyZQ edge\n"), 0o600); err != nil {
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
			return map[string]bool{"ready": true}, nil
		},
	}}
	env, _, _ := edgeEnv(hub)
	env.Config.Hub.KeyFile = identity
	e := devstack.Engine{Manifest: devstack.Manifest{Project: "shop"}, Env: "dev"}
	session, err := connectGateway(t.Context(), t.Context(), env, e, devstack.Plan{}, request{Project: "shop", Environment: "dev"})
	if err == nil || !strings.Contains(err.Error(), "GITSI_GATEWAY_CONTROL") {
		t.Fatalf("connectGateway invalid local options = %v", err)
	}
	if session.call != nil || session.watch != nil {
		t.Fatalf("failed setup returned a live session: %+v", session)
	}
	if len(commands) != 2 || commands[0].Verb != "up" || commands[1].Action != "show" {
		t.Fatalf("hub pairing commands = %+v", commands)
	}
}
