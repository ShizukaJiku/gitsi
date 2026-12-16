package gateway

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"strings"
	"sync"
	"testing"
	"time"
)

type failedProbeStream struct{ writeErr, readErr error }

func (s failedProbeStream) Read([]byte) (int, error)  { return 0, s.readErr }
func (s failedProbeStream) Write([]byte) (int, error) { return 0, s.writeErr }
func (failedProbeStream) Close() error                { return nil }

type probeStream struct{ *bytes.Buffer }

func (probeStream) Close() error { return nil }

func TestRunProbeCheck(t *testing.T) {
	// The reply starts with one of the expected prefixes: the check passes.
	client, server := net.Pipe()
	go func() {
		buf := make([]byte, 16)
		_, _ = server.Read(buf)
		_, _ = server.Write([]byte("+PONG\r\n"))
	}()
	if err := runProbeCheck(context.Background(), client, &ProbeCheck{Send: []byte("PING\r\n"), Expect: []string{"+PONG", "-NOAUTH "}}); err != nil {
		t.Fatalf("a matching reply must pass: %v", err)
	}

	// The reply is not one the check recognises.
	client, server = net.Pipe()
	go func() { _, _ = server.Write([]byte("garbage")) }()
	if err := runProbeCheck(context.Background(), client, &ProbeCheck{Expect: []string{"+PONG"}}); err == nil {
		t.Fatal("an unrecognised reply must fail")
	}

	// The path opens but nothing answers: bounded by ctx, it times out instead of hanging.
	client, server = net.Pipe()
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	err := runProbeCheck(ctx, client, &ProbeCheck{Expect: []string{"x"}})
	_ = client.Close()
	_ = server.Close()
	if err == nil || err.Error() != "protocol check timed out: the path opened but did not answer" {
		t.Fatalf("a silent path must time out: %v", err)
	}
}

func TestProbeConnAdaptsStreamsWithoutAddressesOrDeadlines(t *testing.T) {
	conn := probeConn{ReadWriteCloser: probeStream{bytes.NewBufferString("reply")}}
	if conn.LocalAddr() != nil || conn.RemoteAddr() != nil {
		t.Fatal("a mux stream reported socket addresses")
	}
	for _, err := range []error{conn.SetDeadline(time.Now()), conn.SetReadDeadline(time.Now()), conn.SetWriteDeadline(time.Now())} {
		if err != nil {
			t.Fatalf("a mux stream deadline returned %v", err)
		}
	}
	data, err := io.ReadAll(conn)
	if err != nil || string(data) != "reply" {
		t.Fatalf("stream read %q, %v", data, err)
	}
}

func TestProbeExchangeHandlesWriteOnlyAndFailurePaths(t *testing.T) {
	var buf bytes.Buffer
	if err := probeExchange(context.Background(), probeStream{&buf}, &ProbeCheck{Send: []byte("PING")}); err != nil || buf.String() != "PING" {
		t.Fatalf("write-only probe = %v, sent %q", err, buf.String())
	}
	if err := probeExchange(context.Background(), failedProbeStream{writeErr: errors.New("write blocked")}, &ProbeCheck{Send: []byte("PING")}); err == nil || !strings.Contains(err.Error(), "protocol check failed: write blocked") {
		t.Fatalf("write failure = %v", err)
	}
	if err := probeExchange(context.Background(), failedProbeStream{readErr: errors.New("handshake read failed")}, &ProbeCheck{TLS: true, TLSName: "localhost"}); err == nil || !strings.Contains(err.Error(), "TLS check failed") {
		t.Fatalf("TLS handshake failure = %v", err)
	}
}

// A check with an exchange needs the edge to keep the connection open, unlike a plain probe.
func TestProbeCheckTalksThroughTheEdge(t *testing.T) {
	server, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	go func() {
		for {
			conn, err := server.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				if _, err := io.ReadFull(conn, make([]byte, 4)); err == nil {
					io.WriteString(conn, "PONG")
				}
			}()
		}
	}()
	c := empty()
	c.Targets["db"] = target{Address: server.Addr().String(), Consumer: "db"}
	edge := &runtime{ctx: t.Context(), opts: Options{Edge: true}, state: state{}.publish(c), history: newHistory(t.TempDir())}
	near, far := net.Pipe()
	var serving sync.WaitGroup
	defer serving.Wait() // they write the history, in a folder the test removes
	defer near.Close()
	defer far.Close()
	hubMux, edgeMux := newMux(near), newMux(far)
	go edgeMux.run(func() {}, func(m message) error {
		s := edgeMux.add(m.Stream)
		serving.Go(func() { edge.openTarget(edge.ctx, edgeMux, s, *m.Open) })
		return nil
	})
	go hubMux.run(func() {}, func(m message) error { hubMux.answered(m); return nil })
	hub := &runtime{ctx: t.Context(), edges: map[string]*edgeSession{"laptop": {mux: hubMux, catalog: edge.catalog()}}}
	dest := endpoint{Edge: "laptop", Target: "db", Revision: 1}
	for name, check := range map[string]*ProbeCheck{"tcp": nil, "protocol": {Send: []byte("PING"), Expect: []string{"PONG"}}} {
		if got, err := hub.probe(dest, "db", check); err != nil || got[name] != "reachable" {
			t.Errorf("%s check: %v, %v", name, got, err)
		}
	}
}
