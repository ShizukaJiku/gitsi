package gateway

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"strings"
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
