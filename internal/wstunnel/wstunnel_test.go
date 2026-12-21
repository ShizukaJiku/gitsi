package wstunnel

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"

	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/wstunnel/wstest"
)

// echo answers each binary message with the same bytes, pings first, and splits its answers in two frames.
func echo(t *testing.T, br *bufio.Reader, w io.Writer) {
	wstest.WriteFrame(w, true, opPing, []byte("are you there"))
	for {
		op, p := wstest.ReadFrame(t, br)
		switch op {
		case opPong:
			if string(p) != "are you there" {
				t.Errorf("pong %q", p)
			}
		case opBinary:
			half := len(p) / 2
			wstest.WriteFrame(w, false, opBinary, p[:half])
			wstest.WriteFrame(w, true, opContinuation, p[half:])
		case opClose:
			wstest.WriteFrame(w, true, opClose, p)
			return
		default:
			return
		}
	}
}

// The token goes in the upgrade's headers, the bytes come back in order whatever the frames, and a ping is answered.
func TestPipeCarriesTheStreamThroughTheTunnel(t *testing.T) {
	tn := wstest.New(t, echo)
	c, err := Dial(context.Background(), tn.Host(), Token{ClientID: "id.access", ClientSecret: "s3cret"}.Header(), tn.TLS())
	if err != nil {
		t.Fatal(err)
	}
	h := <-tn.Headers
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
	tn := wstest.New(t, echo)
	tn.Status = http.StatusForbidden
	_, err := Dial(context.Background(), tn.Host(), nil, tn.TLS())
	if !errors.As(err, new(*RefusedError)) || !strings.Contains(err.Error(), "403") {
		t.Fatalf("%v", err)
	}
	tn.Status, tn.Accept = 0, "bm90IHRoZSBrZXk="
	if _, err := Dial(context.Background(), tn.Host(), nil, tn.TLS()); err == nil || !strings.Contains(err.Error(), "handshake") {
		t.Fatalf("a wrong accept key: %v", err)
	}
	// and a host that is not the certificate's is refused by TLS
	if _, err := Dial(context.Background(), tn.Host(), nil, nil); err == nil {
		t.Fatal("an untrusted certificate must be refused")
	}
}

// The peer closing ends the pipe even when stdin stays open, as ssh's does until the process exits.
func TestThePeersCloseEndsThePipe(t *testing.T) {
	tn := wstest.New(t, func(t *testing.T, br *bufio.Reader, w io.Writer) {
		wstest.WriteFrame(w, true, opBinary, []byte("bye"))
		wstest.WriteFrame(w, true, opClose, []byte{0x03, 0xe8})
		wstest.ReadFrame(t, br) // the close answer
	})
	c, err := Dial(context.Background(), tn.Host(), nil, tn.TLS())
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
		tn := wstest.New(t, func(t *testing.T, br *bufio.Reader, w io.Writer) { w.Write(frame); wstest.ReadFrame(t, br) })
		c, err := Dial(context.Background(), tn.Host(), nil, tn.TLS())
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
	tn := wstest.New(t, func(t *testing.T, br *bufio.Reader, w io.Writer) {
		for {
			op, p := wstest.ReadFrame(t, br)
			if op != opBinary {
				return
			}
			got <- string(p)
		}
	})
	c, err := Dial(context.Background(), tn.Host(), nil, tn.TLS())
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

// After its close frame the client sends nothing (RFC 6455, 5.5.1): no pong to a late ping and no second close in answer to the
// peer's. A peer that already closed its socket would answer those with a reset, which discards what the client still had to read.
func TestNothingIsSentAfterTheClose(t *testing.T) {
	after := make(chan []byte, 4)
	tn := wstest.New(t, func(t *testing.T, br *bufio.Reader, w io.Writer) {
		if op, _ := wstest.ReadFrame(t, br); op != opClose {
			t.Errorf("first frame %d, want the close", op)
		}
		wstest.WriteFrame(w, true, opPing, []byte("late"))
		wstest.WriteFrame(w, true, opClose, []byte{0x03, 0xe8})
		for {
			op, p := wstest.ReadFrame(t, br)
			if op == 0 {
				close(after)
				return
			}
			after <- append([]byte{op}, p...)
		}
	})
	c, err := Dial(context.Background(), tn.Host(), nil, tn.TLS())
	if err != nil {
		t.Fatal(err)
	}
	if err := c.CloseWrite(); err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(io.Discard, c); err != nil {
		t.Fatal(err)
	}
	c.Close()
	for f := range after {
		t.Errorf("sent after the close: opcode %d", f[0])
	}
}
