package wstunnel

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"errors"
	"io"

	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// serverFrame reads one client frame, which must be masked, and returns its opcode and payload.
func serverFrame(t *testing.T, br *bufio.Reader) (byte, []byte) {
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

// writeServerFrame writes one unmasked frame; fin false leaves the message open for continuation frames.
func writeServerFrame(w io.Writer, fin bool, op byte, p []byte) {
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

// tunnel is a local TLS WebSocket server in front of serve, which gets the stream of bytes of each connection.
type tunnel struct {
	srv     *httptest.Server
	headers chan http.Header
	status  int // when not 0, the upgrade is refused with it
	accept  string
}

func newTunnel(t *testing.T, serve func(t *testing.T, br *bufio.Reader, w io.Writer)) *tunnel {
	t.Helper()
	tn := &tunnel{headers: make(chan http.Header, 8)}
	tn.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tn.headers <- r.Header.Clone()
		if tn.status != 0 {
			w.WriteHeader(tn.status)
			return
		}
		conn, rw, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close()
		accept := acceptKey(r.Header.Get("Sec-WebSocket-Key"))
		if tn.accept != "" {
			accept = tn.accept
		}
		rw.WriteString("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: " + accept + "\r\n\r\n")
		rw.Flush()
		serve(t, rw.Reader, conn)
	}))
	t.Cleanup(tn.srv.Close)
	return tn
}

func (tn *tunnel) host() string { return tn.srv.Listener.Addr().String() }

func (tn *tunnel) tls() *tls.Config {
	pool := x509.NewCertPool()
	pool.AddCert(tn.srv.Certificate())
	return &tls.Config{RootCAs: pool}
}

// echo answers each binary message with the same bytes, pings first, and splits its answers in two frames.
func echo(t *testing.T, br *bufio.Reader, w io.Writer) {
	writeServerFrame(w, true, opPing, []byte("are you there"))
	for {
		op, p := serverFrame(t, br)
		switch op {
		case opPong:
			if string(p) != "are you there" {
				t.Errorf("pong %q", p)
			}
		case opBinary:
			half := len(p) / 2
			writeServerFrame(w, false, opBinary, p[:half])
			writeServerFrame(w, true, opContinuation, p[half:])
		case opClose:
			writeServerFrame(w, true, opClose, p)
			return
		default:
			return
		}
	}
}

// The token goes in the upgrade's headers, the bytes come back in order whatever the frames, and a ping is answered.
func TestPipeCarriesTheStreamThroughTheTunnel(t *testing.T) {
	tn := newTunnel(t, echo)
	c, err := Dial(context.Background(), tn.host(), Token{ClientID: "id.access", ClientSecret: "s3cret"}.Header(), tn.tls())
	if err != nil {
		t.Fatal(err)
	}
	h := <-tn.headers
	if h.Get(headerClientID) != "id.access" || h.Get(headerClientSecret) != "s3cret" || h.Get("Sec-WebSocket-Version") != "13" {
		t.Errorf("headers: %v", h)
	}
	big := bytes.Repeat([]byte("0123456789abcdef"), 70000/16) // over 65535: the 64-bit length
	in := io.MultiReader(strings.NewReader("SSH-2.0-OpenSSH\r\n"), bytes.NewReader(big))
	var out bytes.Buffer
	if err := Pipe(c, in, &out); err != nil {
		t.Fatal(err)
	}
	if want := "SSH-2.0-OpenSSH\r\n" + string(big); out.String() != want {
		t.Fatalf("got %d bytes, want %d", out.Len(), len(want))
	}
}

// A refused upgrade (an expired token) says so with its status; an answer without the right accept key is not a WebSocket.
func TestARefusedUpgradeIsReportedClearly(t *testing.T) {
	tn := newTunnel(t, echo)
	tn.status = http.StatusForbidden
	_, err := Dial(context.Background(), tn.host(), nil, tn.tls())
	if !errors.As(err, new(*RefusedError)) || !strings.Contains(err.Error(), "403") {
		t.Fatalf("%v", err)
	}
	tn.status, tn.accept = 0, "bm90IHRoZSBrZXk="
	if _, err := Dial(context.Background(), tn.host(), nil, tn.tls()); err == nil || !strings.Contains(err.Error(), "handshake") {
		t.Fatalf("a wrong accept key: %v", err)
	}
	// and a host that is not the certificate's is refused by TLS
	if _, err := Dial(context.Background(), tn.host(), nil, nil); err == nil {
		t.Fatal("an untrusted certificate must be refused")
	}
}

// The peer closing ends the pipe even when stdin stays open, as ssh's does until the process exits.
func TestThePeersCloseEndsThePipe(t *testing.T) {
	tn := newTunnel(t, func(t *testing.T, br *bufio.Reader, w io.Writer) {
		writeServerFrame(w, true, opBinary, []byte("bye"))
		writeServerFrame(w, true, opClose, []byte{0x03, 0xe8})
		serverFrame(t, br) // the close answer
	})
	c, err := Dial(context.Background(), tn.host(), nil, tn.tls())
	if err != nil {
		t.Fatal(err)
	}
	pr, pw := io.Pipe()
	defer pw.Close()
	var out bytes.Buffer
	done := make(chan error, 1)
	go func() { done <- Pipe(c, pr, &out) }()
	select {
	case err := <-done:
		if err != nil || out.String() != "bye" {
			t.Fatalf("%v %q", err, out.String())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the pipe did not end when the peer closed")
	}
}

// A server must not mask, and an unknown opcode is an error: neither is taken as data.
func TestABrokenPeerIsAnError(t *testing.T) {
	for name, frame := range map[string][]byte{
		"masked":  {0x82, 0x81, 1, 2, 3, 4, 'x' ^ 1},
		"opcode":  {0x83, 0x00},
		"control": append([]byte{0x89, 126, 0, 200}, make([]byte, 200)...),
	} {
		tn := newTunnel(t, func(t *testing.T, br *bufio.Reader, w io.Writer) { w.Write(frame); serverFrame(t, br) })
		c, err := Dial(context.Background(), tn.host(), nil, tn.tls())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := c.Read(make([]byte, 8)); err == nil {
			t.Errorf("%s: no error", name)
		}
		c.Close()
	}
}

// Writes from several goroutines never interleave inside a frame.
func TestConcurrentWritesKeepTheirFrames(t *testing.T) {
	got := make(chan string, 64)
	tn := newTunnel(t, func(t *testing.T, br *bufio.Reader, w io.Writer) {
		for {
			op, p := serverFrame(t, br)
			if op != opBinary {
				return
			}
			got <- string(p)
		}
	})
	c, err := Dial(context.Background(), tn.host(), nil, tn.tls())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			msg := strings.Repeat(string(rune('a'+i)), 3000)
			if _, err := c.Write([]byte(msg)); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	for range 8 {
		select {
		case m := <-got:
			if strings.Count(m, m[:1]) != len(m) {
				t.Fatalf("a frame mixed two writes: %.20q", m)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("missing frames")
		}
	}
}
