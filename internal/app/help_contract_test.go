package app

import (
	"bytes"
	"context"
	"io"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/module"
	"github.com/ShizukaJiku/gitsi/internal/transport"
)

func TestOfflineHelpTransportNeverContactsNetwork(t *testing.T) {
	ctx := context.Background()
	if _, err := (offline{}).Run(ctx, "command"); err != errOffline {
		t.Fatalf("offline Run error = %v", err)
	}
	if _, err := (offline{}).Stream(ctx, "command"); err != errOffline {
		t.Fatalf("offline Stream error = %v", err)
	}
	if _, err := (offline{}).Forward(ctx, []transport.Forward{{LocalPort: 15432, RemotePort: 5432}}); err != errOffline {
		t.Fatalf("offline Forward error = %v", err)
	}
}

func TestCompleteCommandWritesCandidatesForPrefixedEmptyAndRoleFilteredWords(t *testing.T) {
	reg := mustRegistry(t)
	cfg := config.Default()
	var out bytes.Buffer
	newEnv := func() *module.Env { return &module.Env{Config: cfg, Stdout: io.Discard, Stderr: io.Discard} }
	for _, args := range [][]string{{}, {"cur:ver"}, {"help"}, {"cur:status", "gateway"}} {
		out.Reset()
		if code := completeCmd(context.Background(), reg, cfg, args, newEnv, &out); code != 0 {
			t.Fatalf("completeCmd(%v) = %d", args, code)
		}
		if len(args) == 0 && out.Len() == 0 {
			t.Fatal("empty completion request produced no candidates")
		}
		if len(args) == 1 && args[0] == "cur:ver" && out.String() != "version\n" {
			t.Fatalf("version prefix candidates = %q", out.String())
		}
	}
	cfg.Role = config.RoleEdge
	out.Reset()
	completeCmd(context.Background(), reg, cfg, []string{"cur:li", "gateway"}, newEnv, &out)
	if out.Len() != 0 {
		t.Fatalf("hub-only group offered to edge role: %q", out.String())
	}
}
