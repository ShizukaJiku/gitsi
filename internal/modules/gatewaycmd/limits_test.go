package gatewaycmd

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/gateway"
	"github.com/ShizukaJiku/gitsi/internal/hubclient"
	"github.com/ShizukaJiku/gitsi/internal/testhome"
)

// pair starts a hub and an edge connected to it.
func pair(t *testing.T, allowed func() bool, wrap func(gateway.DialHub) gateway.DialHub) (gateway.Options, gateway.Options) {
	t.Helper()
	token := strings.Repeat("t", 64)
	hubOpts := gateway.Options{Directory: t.TempDir(), Control: testhome.FreeAddress()}
	edgeOpts := gateway.Options{Directory: t.TempDir(), Control: testhome.FreeAddress(), Edge: true, ID: "vpn", Token: token, Allowed: allowed}
	start(t, hubOpts, nil)
	call(t, hubOpts, gateway.Command{Verb: "edge", Action: "trust", Name: "vpn", Token: token})
	var dial gateway.DialHub = func(ctx context.Context) (*hubclient.Conn, error) {
		return hubclient.Dial(ctx, sshFixture{hubOpts.Control}, gateway.Capability)
	}
	if wrap != nil {
		dial = wrap(dial)
	}
	start(t, edgeOpts, dial)
	return hubOpts, edgeOpts
}

// offerRoute offers a destination on the edge and publishes a hub listener that only uses it.
func offerRoute(t *testing.T, hubOpts, edgeOpts gateway.Options, name, consumer, destination string) int {
	t.Helper()
	call(t, edgeOpts, gateway.Command{Verb: "target", Action: "add", Name: name, Address: destination, Consumer: consumer})
	call(t, edgeOpts, gateway.Command{Verb: "config", Action: "apply"})
	await(t, func() bool {
		status, err := gateway.Call(t.Context(), hubOpts, gateway.Command{Verb: "edge", Action: "show", Name: "vpn"})
		return err == nil && strings.Contains(string(status), `"revisions":[1]`)
	})
	_, portText, _ := net.SplitHostPort(testhome.FreeAddress())
	port, err := strconv.Atoi(portText)
	if err != nil {
		t.Fatal(err)
	}
	call(t, hubOpts, gateway.Command{Verb: "listener", Action: "add", Name: name, Port: port, Consumer: consumer, EdgeOnly: true})
	call(t, hubOpts, gateway.Command{Verb: "profile", Action: "set", Name: name, Profile: "edge", Edge: "vpn", Target: name, Revision: 1})
	call(t, hubOpts, gateway.Command{Verb: "config", Action: "apply"})
	return port
}

func publish(t *testing.T, destination string, allowed func() bool, wrap func(gateway.DialHub) gateway.DialHub) string {
	t.Helper()
	hubOpts, edgeOpts := pair(t, allowed, wrap)
	return net.JoinHostPort("127.0.0.1", strconv.Itoa(offerRoute(t, hubOpts, edgeOpts, "db", "app", destination)))
}

// edgeOnlyRoute publishes a hub listener whose only destination is an echo server offered by the edge.
func edgeOnlyRoute(t *testing.T, allowed func() bool, wrap func(gateway.DialHub) gateway.DialHub) string {
	t.Helper()
	echo, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { echo.Close() })
	go func() {
		for {
			conn, err := echo.Accept()
			if err != nil {
				return
			}
			go func() { defer conn.Close(); _, _ = io.Copy(conn, conn) }()
		}
	}()
	return publish(t, echo.Addr().String(), allowed, wrap)
}

func roundTrip(conn net.Conn) error {
	if _, err := io.WriteString(conn, "ping"); err != nil {
		return err
	}
	_, err := io.ReadFull(conn, make([]byte, 4))
	return err
}

func TestDisablingTheGatewayClosesOpenStreams(t *testing.T) {
	var allowed atomic.Bool
	allowed.Store(true)
	address := edgeOnlyRoute(t, allowed.Load, nil)
	conn := connection(t, address)
	if err := roundTrip(conn); err != nil {
		t.Fatal(err)
	}
	allowed.Store(false)
	_, err := conn.Read(make([]byte, 1))
	if failure, ok := err.(net.Error); err == nil || ok && failure.Timeout() {
		t.Fatalf("an open stream survived disabling the gateway: %v", err)
	}
}

// A connection pool opens many connections at once. They all share the edge's one SSH session.
func TestBurstOfConnectionsSharesOneSSHSession(t *testing.T) {
	var logins atomic.Int32
	address := edgeOnlyRoute(t, nil, func(dial gateway.DialHub) gateway.DialHub {
		return func(ctx context.Context) (*hubclient.Conn, error) {
			logins.Add(1)
			return dial(ctx)
		}
	})
	var failed atomic.Int32
	var clients sync.WaitGroup
	for range 60 {
		clients.Go(func() {
			conn, err := net.DialTimeout("tcp", address, time.Second)
			if err != nil {
				failed.Add(1)
				return
			}
			defer conn.Close()
			conn.SetDeadline(time.Now().Add(12 * time.Second))
			if roundTrip(conn) != nil {
				failed.Add(1)
			}
		})
	}
	clients.Wait()
	if failed.Load() != 0 || logins.Load() != 1 {
		t.Fatalf("%d of 60 connections failed; %d SSH logins", failed.Load(), logins.Load())
	}
}

// A client that stops reading must not stall the other connections of the session, nor lose bytes when it resumes.
func TestASlowConnectionDoesNotStallTheOthers(t *testing.T) {
	address := edgeOnlyRoute(t, nil, nil)
	slow := connection(t, address)
	slow.SetDeadline(time.Now().Add(30 * time.Second))
	sent := make([]byte, 16<<20) // far beyond one stream window and the socket buffers
	for i := range sent {
		sent[i] = byte(i % 251)
	}
	written := make(chan error, 1)
	go func() {
		_, err := slow.Write(sent)
		if err == nil {
			err = slow.CloseWrite()
		}
		written <- err
	}()
	time.Sleep(300 * time.Millisecond) // nothing is read yet: the echo backs up
	for range 5 {
		if err := roundTrip(connection(t, address)); err != nil {
			t.Fatalf("a blocked connection stalled another: %v", err)
		}
	}
	got, err := io.ReadAll(slow)
	if err != nil || !bytes.Equal(got, sent) {
		t.Fatalf("received %d of %d bytes: %v", len(got), len(sent), err)
	}
	if err := <-written; err != nil {
		t.Fatal(err)
	}
}

// The destination may finish first (a response without keep-alive): the client must see the end while it can still send.
func TestDestinationHalfCloseReachesTheClient(t *testing.T) {
	received := make(chan string, 1)
	server, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { server.Close() })
	go func() {
		conn, err := server.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		_, _ = io.WriteString(conn, "banner")
		_ = conn.(*net.TCPConn).CloseWrite()
		data, _ := io.ReadAll(conn)
		received <- string(data)
	}()
	conn := connection(t, publish(t, server.Addr().String(), nil, nil))
	got, err := io.ReadAll(conn)
	if err != nil || string(got) != "banner" {
		t.Fatalf("received %q: %v", got, err)
	}
	if _, err := io.WriteString(conn, "after the end"); err != nil {
		t.Fatal(err)
	}
	conn.CloseWrite()
	select {
	case data := <-received:
		if data != "after the end" {
			t.Fatalf("the destination received %q", data)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the destination did not receive what followed its half-close")
	}
}

// The edge learns over its own session which devstack targets the hub stopped using; nothing else has to ask the hub.
func TestUnusedDevstackTargetsBecomeIdle(t *testing.T) {
	grace := gateway.IdleGrace
	gateway.IdleGrace = 500 * time.Millisecond
	t.Cleanup(func() { gateway.IdleGrace = grace })
	const name = "ds-0123456789abcdef"
	hubOpts, edgeOpts := pair(t, nil, nil)
	port := offerRoute(t, hubOpts, edgeOpts, name, name, "127.0.0.1:1")
	idle := func() bool {
		raw, err := gateway.Call(t.Context(), edgeOpts, gateway.Command{Verb: "target", Action: "list"})
		var list struct{ Idle []string }
		return err == nil && json.Unmarshal(raw, &list) == nil && slices.Contains(list.Idle, name)
	}
	time.Sleep(2 * time.Second)
	if idle() {
		t.Fatalf("a target used by the listener on port %d is not idle", port)
	}
	call(t, hubOpts, gateway.Command{Verb: "listener", Action: "remove", Name: name})
	call(t, hubOpts, gateway.Command{Verb: "config", Action: "apply"})
	await(t, idle)
}
