package gateway

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"time"
)

// runProbeCheck runs a resolved application-protocol check over an opened stream: optional TLS, an optional request, and the
// replies that count as healthy. The caller resolves what to send and expect; the gateway holds no per-protocol knowledge. It
// is bounded by ctx: a stream that never answers makes the probe time out rather than hang.
func runProbeCheck(ctx context.Context, conn io.ReadWriteCloser, c *ProbeCheck) error {
	done := make(chan error, 1)
	go func() { done <- probeExchange(ctx, conn, c) }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return errors.New("protocol check timed out: the path opened but did not answer")
	}
}

func probeExchange(ctx context.Context, conn io.ReadWriteCloser, c *ProbeCheck) error {
	var stream io.ReadWriter = conn
	if c.TLS {
		tlsConn := tls.Client(probeConn{conn}, &tls.Config{ServerName: c.TLSName, MinVersion: tls.VersionTLS12})
		if err := tlsConn.HandshakeContext(ctx); err != nil {
			return fmt.Errorf("TLS check failed: %w", err)
		}
		stream = tlsConn
	}
	if len(c.Send) > 0 {
		if _, err := stream.Write(c.Send); err != nil {
			return fmt.Errorf("protocol check failed: %w", err)
		}
	}
	if len(c.Expect) == 0 {
		return nil // opening the connection (and the TLS handshake, if any) is the whole check
	}
	if !MatchPrefix(stream, c.Expect) {
		return errors.New("protocol check failed: the server answered something this check does not recognise")
	}
	return nil
}

// MatchPrefix reports whether r starts with one of the prefixes, and reads no further than the shortest one that may still match.
func MatchPrefix(r io.Reader, prefixes []string) bool {
	var got []byte
	for {
		next := 0
		for _, p := range prefixes {
			switch {
			case strings.HasPrefix(string(got), p):
				return true
			case strings.HasPrefix(p, string(got)) && (next == 0 || len(p) < next):
				next = len(p)
			}
		}
		if next == 0 {
			return false
		}
		more := make([]byte, next-len(got))
		if _, err := io.ReadFull(r, more); err != nil {
			return false
		}
		got = append(got, more...)
	}
}

// probeConn adapts a mux stream (a ReadWriteCloser) to net.Conn so crypto/tls can run over it. The deadline and address
// methods are no-ops: the read is bounded by the probe's context, not by connection deadlines.
type probeConn struct{ io.ReadWriteCloser }

func (probeConn) LocalAddr() net.Addr              { return nil }
func (probeConn) RemoteAddr() net.Addr             { return nil }
func (probeConn) SetDeadline(time.Time) error      { return nil }
func (probeConn) SetReadDeadline(time.Time) error  { return nil }
func (probeConn) SetWriteDeadline(time.Time) error { return nil }
