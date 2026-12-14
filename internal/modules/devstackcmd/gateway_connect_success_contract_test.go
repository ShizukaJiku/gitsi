package devstackcmd

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/devstack"
	"github.com/ShizukaJiku/gitsi/internal/gateway"
	"github.com/ShizukaJiku/gitsi/internal/hubclient"
	"github.com/ShizukaJiku/gitsi/internal/hubop"
)

func TestConnectGatewayCompletesControlSetupWithoutRemoteTargets(t *testing.T) {
	project := fmt.Sprintf("coverage-%d", time.Now().UnixNano())
	keyPart := base64.RawStdEncoding.EncodeToString([]byte(project + "-public-key-material"))
	publicKey := "ssh-ed25519 " + keyPart + " fixture\n"
	identity := filepath.Join(t.TempDir(), "paired-key")
	if err := os.WriteFile(identity+".pub", []byte(publicKey), 0o600); err != nil {
		t.Fatal(err)
	}

	hash := sha256.Sum256([]byte(project + "/" + keyPart))
	id := fmt.Sprintf("ds-%x", hash[:8])
	port := 20000 + (int(hash[0])*256+int(hash[1]))%20000
	control := fmt.Sprintf("127.0.0.1:%d", port)
	probe, err := net.Listen("tcp", control)
	if err != nil {
		t.Skipf("deterministic control port %s is unavailable: %v", control, err)
	}
	_ = probe.Close()

	base := t.TempDir()
	directory := filepath.Join(base, "devstack", project)
	if err := os.MkdirAll(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GITSI_GATEWAY_DIR", base)
	t.Setenv("GITSI_GATEWAY_CONTROL", control)
	t.Setenv("GITSI_GATEWAY_NETWORKS", "")
	runCtx, cancel := context.WithCancel(t.Context())
	runDone := make(chan error, 1)
	go func() {
		runDone <- gateway.Run(runCtx, gateway.Options{
			Edge: true, ID: id, IdentityFile: identity, Directory: directory, Control: control,
			Allowed: func() bool { return true },
		}, func(context.Context) (*hubclient.Conn, error) { return nil, context.Canceled })
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-runDone:
		case <-time.After(3 * time.Second):
			t.Error("local edge gateway did not stop after cancellation")
		}
	})

	ready := false
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case err := <-runDone:
			t.Fatalf("local edge gateway stopped before control was ready: %v", err)
		default:
		}
		if _, err := gateway.Call(t.Context(), gateway.Options{Directory: directory, Control: control}, gateway.Command{Verb: "status"}); err == nil {
			ready = true
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !ready {
		t.Fatal("local edge gateway control did not become ready")
	}

	var commands []gateway.Command
	hub := &hubFake{ops: map[string]hubop.Handler{
		"devstack.gateway": func(_ context.Context, raw json.RawMessage, _ func(hubop.Event)) (any, error) {
			var req request
			if err := json.Unmarshal(raw, &req); err != nil {
				return nil, err
			}
			commands = append(commands, req.Command)
			switch req.Command.Verb {
			case "up":
				return map[string]bool{"ready": true}, nil
			case "edge":
				if req.Command.Action != "show" || req.Command.Name != id {
					t.Fatalf("unexpected edge query: %+v", req.Command)
				}
				return map[string]any{"connected": true, "targets": map[string]any{}}, nil
			default:
				t.Fatalf("unexpected hub gateway command: %+v", req.Command)
				return nil, nil
			}
		},
	}}
	env, _, _ := edgeEnv(hub)
	env.Config.Hub.KeyFile = identity
	e := devstack.Engine{Env: "dev", Manifest: devstack.Manifest{Project: project}}
	session, err := connectGateway(t.Context(), t.Context(), env, e, devstack.Plan{}, request{Project: project, Environment: "dev"})
	if err != nil {
		t.Fatalf("connectGateway = %v", err)
	}
	if session.call == nil || session.watch != nil || len(session.candidates) != 0 {
		t.Fatalf("unexpected edge session: call=%v watch=%v candidates=%v", session.call != nil, session.watch, session.candidates)
	}
	if len(commands) != 3 || commands[0].Verb != "up" || commands[1].Action != "show" || commands[1].Name != id ||
		commands[2].Action != "show" || commands[2].Name != id {
		t.Fatalf("hub commands = %+v", commands)
	}
}
