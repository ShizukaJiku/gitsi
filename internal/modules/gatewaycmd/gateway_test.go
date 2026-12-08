package gatewaycmd

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/gateway"
	"github.com/ShizukaJiku/gitsi/internal/hub"
	"github.com/ShizukaJiku/gitsi/internal/hubclient"
	"github.com/ShizukaJiku/gitsi/internal/proto"
	"github.com/ShizukaJiku/gitsi/internal/transport"
)

type sshFixture struct{ address string }

func (sshFixture) Run(context.Context, string) (transport.Result, error) {
	return transport.Result{}, nil
}

func (f sshFixture) Stream(ctx context.Context, _ string) (transport.Stream, error) {
	client, server := net.Pipe()
	go func() {
		defer server.Close()
		stop := context.AfterFunc(ctx, func() { server.Close() })
		defer stop()
		_ = hub.Serve(ctx, proto.NewArmorReader(server), proto.NewArmorWriter(server),
			hub.Config{Caps: []string{gateway.Capability}, Handler: &bridge{address: f.address}})
	}()
	return client, nil
}

func (sshFixture) OpenForward(context.Context, []transport.Forward) (transport.Tunnel, error) {
	panic("gateway must use the edge's SSH stdio stream")
}

func (sshFixture) Forward(context.Context, []transport.Forward) (transport.Tunnel, error) {
	panic("gateway must use the edge's SSH stdio stream")
}

func freeAddr(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := l.Addr().String()
	l.Close()
	return address
}

func start(t *testing.T, opts gateway.Options, dial gateway.DialHub) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- gateway.Run(ctx, opts, dial) }()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(5 * time.Second):
			t.Error("gateway did not stop")
		}
	})
	await(t, func() bool {
		_, err := gateway.Call(t.Context(), opts, gateway.Command{Verb: "status"})
		return err == nil
	})
}

func await(t *testing.T, ready func() bool) {
	t.Helper()
	until := time.Now().Add(12 * time.Second)
	for time.Now().Before(until) {
		if ready() {
			return
		}
		time.Sleep(30 * time.Millisecond)
	}
	t.Fatal("gateway did not reach the expected state")
}

func mirror(t *testing.T, label string) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				conn.SetDeadline(time.Now().Add(7 * time.Second))
				data, err := io.ReadAll(conn)
				if err == nil {
					_, _ = conn.Write(append([]byte(label+":"), data...))
				}
			}()
		}
	}()
	return l.Addr().String()
}

func call(t *testing.T, opts gateway.Options, cmd gateway.Command) string {
	t.Helper()
	data, err := gateway.Call(t.Context(), opts, cmd)
	if err != nil {
		t.Fatalf("%s %s: %v", cmd.Verb, cmd.Action, err)
	}
	return string(data)
}

func connection(t *testing.T, address string) *net.TCPConn {
	t.Helper()
	client, err := net.DialTimeout("tcp", address, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	conn := client.(*net.TCPConn)
	conn.SetDeadline(time.Now().Add(6 * time.Second))
	t.Cleanup(func() { conn.Close() })
	return conn
}

func exchange(t *testing.T, conn *net.TCPConn, want string) {
	t.Helper()
	if _, err := io.WriteString(conn, "hello"); err != nil {
		t.Fatal(err)
	}
	if err := conn.CloseWrite(); err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(conn)
	if err != nil || string(data) != want {
		t.Fatalf("received %q (%v), wanted %q", data, err, want)
	}
}

func TestGatewayUsesEdgeInitiatedSessionsAndKeepsRevisions(t *testing.T) {
	token := strings.Repeat("t", 64)
	hubOpts := gateway.Options{Directory: t.TempDir(), Control: freeAddr(t)}
	edgeOpts := gateway.Options{Directory: t.TempDir(), Control: freeAddr(t), Edge: true, ID: "vpn", Token: token}
	start(t, hubOpts, nil)
	dial := func(ctx context.Context) (*hubclient.Conn, error) {
		return hubclient.Dial(ctx, sshFixture{hubOpts.Control}, gateway.Capability)
	}
	call(t, hubOpts, gateway.Command{Verb: "edge", Action: "trust", Name: "vpn", Token: token})
	start(t, edgeOpts, dial)
	local, remote, replacement := mirror(t, "local"), mirror(t, "edge-1"), mirror(t, "edge-2")
	call(t, edgeOpts, gateway.Command{Verb: "target", Action: "add", Name: "svc", Address: remote, Consumer: "app"})
	call(t, edgeOpts, gateway.Command{Verb: "config", Action: "apply"})
	call(t, edgeOpts, gateway.Command{Verb: "target", Action: "set", Name: "svc", Address: replacement})
	call(t, edgeOpts, gateway.Command{Verb: "config", Action: "apply"})
	await(t, func() bool {
		status, err := gateway.Call(t.Context(), hubOpts, gateway.Command{Verb: "edge", Action: "show", Name: "vpn"})
		return err == nil && strings.Contains(string(status), `"revisions":[1,2]`)
	})

	address := freeAddr(t)
	_, portText, _ := net.SplitHostPort(address)
	var port int
	if err := json.Unmarshal([]byte(portText), &port); err != nil {
		t.Fatal(err)
	}
	call(t, hubOpts, gateway.Command{Verb: "listener", Action: "add", Name: "svc", Port: port, Consumer: "app"})
	call(t, hubOpts, gateway.Command{Verb: "profile", Action: "set", Name: "svc", Profile: "local", Address: local})
	call(t, hubOpts, gateway.Command{Verb: "profile", Action: "set", Name: "svc", Profile: "edge", Edge: "vpn", Target: "svc", Revision: 1})
	call(t, hubOpts, gateway.Command{Verb: "config", Action: "apply"})
	before := connection(t, address)
	// Wait for Accept before switching, independent of client/accept scheduling.
	await(t, func() bool {
		active, _ := gateway.Call(t.Context(), hubOpts, gateway.Command{Verb: "connection", Action: "list"})
		return strings.Contains(string(active), `"profile":"local"`)
	})
	call(t, hubOpts, gateway.Command{Verb: "switch", Name: "svc", Profile: "edge"})
	exchange(t, before, "local:hello")
	exchange(t, connection(t, address), "edge-1:hello")
	call(t, hubOpts, gateway.Command{Verb: "profile", Action: "set", Name: "svc", Profile: "edge", Edge: "vpn", Target: "svc", Revision: 2})
	call(t, hubOpts, gateway.Command{Verb: "config", Action: "apply"})
	exchange(t, connection(t, address), "edge-2:hello")
	call(t, hubOpts, gateway.Command{Verb: "edge", Action: "revoke", Name: "vpn"})
	disconnected := connection(t, address)
	if _, err := disconnected.Read(make([]byte, 1)); err == nil {
		t.Fatal("disconnected edge unexpectedly opened a stream")
	} else if failure, ok := err.(net.Error); ok && failure.Timeout() {
		t.Fatal("disconnected edge left the client waiting instead of closing the connection")
	}
	call(t, hubOpts, gateway.Command{Verb: "switch", Name: "svc", Profile: "local"})
	exchange(t, connection(t, address), "local:hello")
	if log := call(t, hubOpts, gateway.Command{Verb: "logs"}); strings.Contains(log, remote) || strings.Contains(log, token) {
		t.Fatalf("hub diagnostics expose private edge data: %s", log)
	}
}

func TestSSHBridgeRejectsAdminFrames(t *testing.T) {
	b := &bridge{address: "127.0.0.1:1"}
	err := b.HandleSession(t.Context(), proto.Frame{
		Kind: proto.KindGateway, Payload: []byte(`{"type":"admin","command":{"verb":"down"}}`),
	}, strings.NewReader(""), io.Discard)
	if err == nil || !strings.Contains(err.Error(), "registration") {
		t.Fatalf("an SSH peer could reach local administration: %v", err)
	}
}
