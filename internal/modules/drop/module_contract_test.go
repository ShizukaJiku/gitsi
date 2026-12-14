package drop

import (
	"context"
	"net"
	"runtime"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/hub"
	"github.com/ShizukaJiku/gitsi/internal/module"
	"github.com/ShizukaJiku/gitsi/internal/proto"
	"github.com/ShizukaJiku/gitsi/internal/transport"
)

type caplessTransport struct{}

func (caplessTransport) Run(context.Context, string) (transport.Result, error) {
	return transport.Result{}, nil
}
func (caplessTransport) Forward(context.Context, []transport.Forward) (transport.Tunnel, error) {
	return nil, nil
}
func (caplessTransport) Stream(context.Context, string) (transport.Stream, error) {
	client, server := net.Pipe()
	go func() {
		hub.Serve(context.Background(), proto.NewArmorReader(server), proto.NewArmorWriter(server), hub.Config{Agent: "capless-test"})
		server.Close()
	}()
	return client, nil
}

func TestNewReturnsDropModule(t *testing.T) {
	m := New()
	if m.Name() != "drop" || len(m.Commands()) != 2 {
		t.Fatalf("module identity or commands: name=%q commands=%+v", m.Name(), m.Commands())
	}
}

func TestSSHOpenRejectsHubWithoutDropCapability(t *testing.T) {
	_, err := sshOpen(context.Background(), &module.Env{Transport: caplessTransport{}})
	if err == nil || err.Error() != "the hub does not offer the mailbox: on the hub: gitsi update -publish (and, if it was never set up, gitsi setup hub)" {
		t.Fatalf("capability error = %v", err)
	}
}

func TestClipRootReportsInvalidCacheEnvironment(t *testing.T) {
	switch runtime.GOOS {
	case "windows":
		t.Setenv("LocalAppData", "")
	case "linux":
		t.Setenv("XDG_CACHE_HOME", "relative-cache")
	default:
		t.Skip("the invalid cache environment is platform-specific")
	}
	if _, err := (mod{}).clipRoot(); err == nil {
		t.Fatal("invalid cache environment was accepted")
	}
}
