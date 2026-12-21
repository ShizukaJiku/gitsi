package gatewaycmd

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/gateway"
	"github.com/ShizukaJiku/gitsi/internal/module"
	"github.com/ShizukaJiku/gitsi/internal/proto"
	"github.com/ShizukaJiku/gitsi/internal/watch"
)

func TestBridgeRequiresADedicatedGatewayChannel(t *testing.T) {
	b := &bridge{}
	if !b.Handles(proto.KindGateway) || !b.TakesOver(proto.KindGateway) || b.Handles(proto.KindHello) {
		t.Fatal("gateway bridge claimed the wrong protocol kinds")
	}
	if err := b.Handle(context.Background(), proto.Frame{}, io.Discard); err == nil || !strings.Contains(err.Error(), "dedicated channel") {
		t.Fatalf("generic gateway frame returned %v", err)
	}
}

func TestHubHandlerPublishesCapabilityOnlyForHubRole(t *testing.T) {
	dir, home := t.TempDir(), t.TempDir()
	t.Setenv("USERPROFILE", home)
	t.Setenv("HOME", home)
	t.Setenv("GITSI_GATEWAY_DIR", dir)
	t.Setenv("GITSI_GATEWAY_CONTROL", "127.0.0.1:9182")
	edgeHandler, caps := HubHandler(&module.Env{Config: &config.Config{Role: config.RoleEdge}})
	if len(caps) != 0 {
		t.Fatalf("edge role capabilities = %v", caps)
	}
	edge, ok := edgeHandler.(*bridge)
	if !ok {
		t.Fatalf("edge bridge = %#v", edgeHandler)
	}
	if err := edge.HandleSession(context.Background(), proto.Frame{}, strings.NewReader(""), io.Discard); err == nil || !strings.Contains(err.Error(), "unavailable") {
		t.Fatalf("edge role bridge = %v", err)
	}
	t.Setenv("GITSI_GATEWAY_CONTROL", "0.0.0.0:9182")
	unavailable, caps := HubHandler(&module.Env{Config: &config.Config{Role: config.RoleHub}})
	if len(caps) != 0 {
		t.Fatalf("invalid local gateway capabilities = %v", caps)
	}
	unavailableBridge, ok := unavailable.(*bridge)
	if !ok || unavailableBridge.address != "" {
		t.Fatalf("invalid local options bridge = %#v", unavailable)
	}
	t.Setenv("GITSI_GATEWAY_CONTROL", "127.0.0.1:9182")
	hubHandler, caps := HubHandler(&module.Env{Config: &config.Config{Role: config.RoleHub}})
	if len(caps) != 2 || caps[0] != gateway.Capability || caps[1] != gateway.ProxyCapability {
		t.Fatalf("hub capabilities = %v", caps)
	}
	b, ok := hubHandler.(*bridge)
	if !ok || b.address != "127.0.0.1:9182" || b.directory != dir {
		t.Fatalf("hub bridge = %#v", hubHandler)
	}
	b.proxyLost("ana@pc")
	if posted, _ := os.ReadDir(watch.NoticeDir(filepath.Join(home, ".gitsi"))); len(posted) != 1 {
		t.Fatalf("the edge is not told that its proxy was lost: %v", posted)
	}
}

// Each session the carrier carries builds its handlers in its own goroutine (scripts/race.ps1 sees a shared variable).
func TestHubHandlersAreBuiltAtOnce(t *testing.T) {
	home := t.TempDir()
	t.Setenv("USERPROFILE", home)
	t.Setenv("HOME", home)
	t.Setenv("GITSI_GATEWAY_DIR", t.TempDir())
	t.Setenv("GITSI_GATEWAY_CONTROL", "127.0.0.1:9182")
	var both sync.WaitGroup
	for range 2 {
		both.Go(func() { HubHandler(&module.Env{Config: &config.Config{Role: config.RoleHub}}) })
	}
	both.Wait()
}
