package gateway

import (
	"bytes"
	"context"
	"io"
	"net"
	"testing"
	"time"
)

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
