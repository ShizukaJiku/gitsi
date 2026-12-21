// Package wstest is a local TLS WebSocket server for the tests of wstunnel and of tunnel-proxy: it answers the upgrade as a tunnel
// would and hands each connection's bytes to the test. Only tests import it.
package wstest

import (
	"bufio"
	"crypto/sha1"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/binary"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

// Opcodes of RFC 6455 the tests use.
const (
	OpContinuation = 0x0
	OpBinary       = 0x2
	OpClose        = 0x8
	OpPing         = 0x9
	OpPong         = 0xA
)

// Server is a TLS WebSocket server in front of a serve function, which gets the stream of bytes of each connection.
type Server struct {
	srv *httptest.Server
	// Headers receives the headers of each upgrade request.
	Headers chan http.Header
	// Status, when not 0, refuses the upgrade with it. Set it before connecting.
	Status int
	// Accept, when not empty, is sent as Sec-WebSocket-Accept instead of the right key. Set it before connecting.
	Accept string
}

// New starts a server, closed when the test ends.
func New(t *testing.T, serve func(t *testing.T, br *bufio.Reader, w io.Writer)) *Server {
	t.Helper()
	s := &Server{Headers: make(chan http.Header, 8)}
	s.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.Headers <- r.Header.Clone()
		if s.Status != 0 {
			w.WriteHeader(s.Status)
			return
		}
		conn, rw, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close()
		sum := sha1.Sum([]byte(r.Header.Get("Sec-WebSocket-Key") + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
		accept := base64.StdEncoding.EncodeToString(sum[:])
		if s.Accept != "" {
			accept = s.Accept
		}
		rw.WriteString("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: " + accept + "\r\n\r\n")
		rw.Flush()
		serve(t, rw.Reader, conn)
	}))
	t.Cleanup(s.srv.Close)
	return s
}

// Host is the server's host:port.
func (s *Server) Host() string { return s.srv.Listener.Addr().String() }

// TLS is a client configuration that trusts the server's certificate.
func (s *Server) TLS() *tls.Config {
	pool := x509.NewCertPool()
	pool.AddCert(s.srv.Certificate())
	return &tls.Config{RootCAs: pool}
}

// ReadFrame reads one client frame, which must be masked, and returns its opcode and payload; 0 and nil when the stream ended.
func ReadFrame(t *testing.T, br *bufio.Reader) (byte, []byte) {
	t.Helper()
	var h [2]byte
	if _, err := io.ReadFull(br, h[:]); err != nil {
		return 0, nil
	}
	if h[1]&0x80 == 0 {
		t.Error("a client frame must be masked")
	}
	n := uint64(h[1] & 0x7f)
	switch n {
	case 126:
		var e [2]byte
		io.ReadFull(br, e[:])
		n = uint64(binary.BigEndian.Uint16(e[:]))
	case 127:
		var e [8]byte
		io.ReadFull(br, e[:])
		n = binary.BigEndian.Uint64(e[:])
	}
	var mask [4]byte
	io.ReadFull(br, mask[:])
	p := make([]byte, n)
	io.ReadFull(br, p)
	for i := range p {
		p[i] ^= mask[i%4]
	}
	return h[0] & 0x0f, p
}

// WriteFrame writes one unmasked frame; fin false leaves the message open for continuation frames.
func WriteFrame(w io.Writer, fin bool, op byte, p []byte) {
	b := op
	if fin {
		b |= 0x80
	}
	h := []byte{b}
	switch n := len(p); {
	case n < 126:
		h = append(h, byte(n))
	case n < 1<<16:
		h = append(h, 126, byte(n>>8), byte(n))
	default:
		h = append(h, 127)
		h = binary.BigEndian.AppendUint64(h, uint64(n))
	}
	w.Write(append(h, p...))
}

// Echo sends each binary message back in one frame and answers a close with one.
func Echo(t *testing.T, br *bufio.Reader, w io.Writer) {
	for {
		switch op, p := ReadFrame(t, br); op {
		case OpBinary:
			WriteFrame(w, true, OpBinary, p)
		case OpClose:
			WriteFrame(w, true, OpClose, p)
			return
		default:
			return
		}
	}
}
