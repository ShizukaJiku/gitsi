package e2e

import (
	"bytes"
	"context"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/gateway"
	"github.com/ShizukaJiku/gitsi/internal/hubclient"
	"github.com/ShizukaJiku/gitsi/internal/transport"
)

func TestGatewayThroughRealOpenSSH(t *testing.T) {
	home, address := os.Getenv("GITSI_E2E_SSH_HUBHOME"), os.Getenv("GITSI_E2E_GATEWAY_CONTROL")
	if home == "" || address == "" {
		t.Skip("requires the disposable OpenSSH server from scripts/e2e-ssh.ps1")
	}
	hubBin := filepath.Join(home, "gitsi", "gitsi.exe")
	if err := os.MkdirAll(filepath.Dir(hubBin), 0700); err != nil {
		t.Fatal(err)
	}
	buildGitsi(t, hubBin)
	cfgDir := filepath.Join(home, ".gitsi")
	if err := os.MkdirAll(cfgDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "config.json"), []byte(`{"version":1,"role":"hub"}`), 0600); err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(os.Getenv("GITSI_E2E_SSH_PORT"))
	if err != nil {
		t.Fatal(err)
	}
	ssh := &transport.SSHExec{Host: "127.0.0.1", User: os.Getenv("USERNAME"), Port: port, KeyFile: os.Getenv("GITSI_E2E_SSH_KEY")}
	dial := func(ctx context.Context) (*hubclient.Conn, error) {
		return hubclient.Dial(ctx, ssh, gateway.Capability)
	}

	token := strings.Repeat("fixture", 9)
	hubOpts := gateway.Options{Directory: t.TempDir(), Control: address}
	edgeOpts := gateway.Options{Directory: t.TempDir(), Control: freeGatewayAddress(t), Edge: true, ID: "ssh-edge", Token: token}
	startGateway(t, hubOpts, nil)
	gatewayCall(t, hubOpts, gateway.Command{Verb: "edge", Action: "trust", Name: "ssh-edge", Token: token})
	startGateway(t, edgeOpts, dial)
	destination, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { destination.Close() })
	go serveGatewayEcho(destination)
	gatewayCall(t, edgeOpts, gateway.Command{Verb: "target", Action: "add", Name: "binary-service", Address: destination.Addr().String(), Consumer: "fixture"})
	gatewayCall(t, edgeOpts, gateway.Command{Verb: "config", Action: "apply"})
	until := time.Now().Add(25 * time.Second)
	for {
		result := gatewayCall(t, hubOpts, gateway.Command{Verb: "edge", Action: "show", Name: "ssh-edge"})
		if strings.Contains(result, `"binary-service"`) {
			break
		}
		if time.Now().After(until) {
			t.Fatalf("edge target was not advertised over OpenSSH: %s", result)
		}
		time.Sleep(100 * time.Millisecond)
	}
	endpoint := freeGatewayAddress(t)
	_, publicPort, _ := net.SplitHostPort(endpoint)
	listenerPort, _ := strconv.Atoi(publicPort)
	gatewayCall(t, hubOpts, gateway.Command{Verb: "listener", Action: "add", Name: "fixture", Port: listenerPort, Consumer: "fixture"})
	gatewayCall(t, hubOpts, gateway.Command{Verb: "profile", Action: "set", Name: "fixture", Profile: "local", Address: destination.Addr().String()})
	gatewayCall(t, hubOpts, gateway.Command{Verb: "profile", Action: "set", Name: "fixture", Profile: "edge", Edge: "ssh-edge", Target: "binary-service", Revision: 1})
	gatewayCall(t, hubOpts, gateway.Command{Verb: "config", Action: "apply"})
	gatewayCall(t, hubOpts, gateway.Command{Verb: "switch", Name: "fixture", Profile: "edge"})
	conn, err := net.DialTimeout("tcp", endpoint, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(20 * time.Second))
	sent := bytes.Repeat([]byte{0, 0x80, 0xff, 13, 10}, 32768)
	if _, err := conn.Write(sent); err != nil {
		t.Fatal(err)
	}
	if err := conn.(*net.TCPConn).CloseWrite(); err != nil {
		t.Fatal(err)
	}
	received, err := io.ReadAll(conn)
	if err != nil || !bytes.Equal(received, sent) {
		t.Fatalf("binary payload over real SSH: sent %d bytes, got %d (%v)", len(sent), len(received), err)
	}
}

func freeGatewayAddress(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := l.Addr().String()
	l.Close()
	return address
}

func startGateway(t *testing.T, opts gateway.Options, dial gateway.DialHub) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- gateway.Run(ctx, opts, dial) }()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(7 * time.Second):
			t.Error("gateway runtime did not stop")
		}
	})
	until := time.Now().Add(5 * time.Second)
	for time.Now().Before(until) {
		if _, err := gateway.Call(t.Context(), opts, gateway.Command{Verb: "status"}); err == nil {
			return
		}
		time.Sleep(30 * time.Millisecond)
	}
	t.Fatal("gateway runtime did not start")
}

func gatewayCall(t *testing.T, opts gateway.Options, command gateway.Command) string {
	t.Helper()
	data, err := gateway.Call(t.Context(), opts, command)
	if err != nil {
		t.Fatalf("%+v: %v", command.Verb, err)
	}
	return string(data)
}

func serveGatewayEcho(listener net.Listener) {
	for {
		c, err := listener.Accept()
		if err != nil {
			return
		}
		go func() {
			defer c.Close()
			c.SetDeadline(time.Now().Add(20 * time.Second))
			payload, err := io.ReadAll(c)
			if err == nil {
				_, _ = c.Write(payload)
			}
		}()
	}
}
