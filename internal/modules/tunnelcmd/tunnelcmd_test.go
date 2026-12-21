package tunnelcmd

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha1"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/module"
)

// echoTunnel answers the upgrade, sends back each message it gets (one per frame here) and closes after the client does;
// status, when not 0, refuses the upgrade with it. It records the token it was given.
func echoTunnel(t *testing.T, status int, seen *http.Header) string {
	t.Helper()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*seen = r.Header.Clone()
		if status != 0 {
			w.WriteHeader(status)
			return
		}
		conn, rw, _ := w.(http.Hijacker).Hijack()
		defer conn.Close()
		sum := sha1.Sum([]byte(r.Header.Get("Sec-WebSocket-Key") + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
		rw.WriteString("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: " +
			base64.StdEncoding.EncodeToString(sum[:]) + "\r\n\r\n")
		rw.Flush()
		for {
			op, p := readMasked(rw.Reader)
			if op == 0 {
				return
			}
			if op == 8 {
				conn.Write([]byte{0x88, 0x02, 0x03, 0xe8})
				return
			}
			conn.Write(append([]byte{0x82, byte(len(p))}, p...)) // small messages in these tests
		}
	}))
	t.Cleanup(srv.Close)
	pool := x509.NewCertPool()
	pool.AddCert(srv.Certificate())
	old := tlsConfig
	tlsConfig = &tls.Config{RootCAs: pool}
	t.Cleanup(func() { tlsConfig = old })
	return srv.Listener.Addr().String()
}

func readMasked(br *bufio.Reader) (byte, []byte) {
	var h [2]byte
	if _, err := io.ReadFull(br, h[:]); err != nil {
		return 0, nil
	}
	n := int(h[1] & 0x7f)
	var mask [4]byte
	io.ReadFull(br, mask[:])
	p := make([]byte, n)
	io.ReadFull(br, p)
	for i := range p {
		p[i] ^= mask[i%4]
	}
	return h[0] & 0x0f, p
}

// ssh's bytes go through the tunnel and come back on stdout, with the service token from the environment in the upgrade.
func TestTunnelProxyCarriesSSHThroughTheTunnel(t *testing.T) {
	t.Setenv("TUNNEL_SERVICE_TOKEN_ID", "id.access")
	t.Setenv("TUNNEL_SERVICE_TOKEN_SECRET", "s3cret")
	var seen http.Header
	host := echoTunnel(t, 0, &seen)
	var out, errb bytes.Buffer
	env := &module.Env{Stdin: strings.NewReader("SSH-2.0-OpenSSH_9.5\r\n"), Stdout: &out, Stderr: &errb}
	if err := proxy(context.Background(), env, []string{host}); err != nil {
		t.Fatalf("%v %s", err, errb.String())
	}
	if out.String() != "SSH-2.0-OpenSSH_9.5\r\n" || seen.Get("CF-Access-Client-Id") != "id.access" {
		t.Fatalf("out %q, headers %v", out.String(), seen)
	}
}

// A refused upgrade says what to do: save a token, or a new one when the saved one was refused.
func TestTunnelProxySaysWhatToDoWhenRefused(t *testing.T) {
	t.Setenv("TUNNEL_SERVICE_TOKEN_ID", "")
	t.Setenv("TUNNEL_SERVICE_TOKEN_SECRET", "")
	var seen http.Header
	host := echoTunnel(t, http.StatusForbidden, &seen)
	env := &module.Env{Stdin: strings.NewReader(""), Stdout: io.Discard, Stderr: io.Discard}
	if err := proxy(context.Background(), env, []string{host}); err == nil || !strings.Contains(err.Error(), "403") || !strings.Contains(err.Error(), "may require a service token") {
		t.Fatalf("%v", err)
	}
	t.Setenv("TUNNEL_SERVICE_TOKEN_ID", "id.access")
	t.Setenv("TUNNEL_SERVICE_TOKEN_SECRET", "old")
	if err := proxy(context.Background(), env, []string{host}); err == nil || !strings.Contains(err.Error(), "wrong or expired") {
		t.Fatalf("%v", err)
	}
	for _, args := range [][]string{nil, {""}, {"-h"}, {"a", "b"}} {
		if err := proxy(context.Background(), env, args); err == nil || !strings.Contains(err.Error(), "usage") {
			t.Errorf("%q: %v", args, err)
		}
	}
}

// The provider answering for a hub whose tunnel is down (Cloudflare's 530) is not a token problem: it says to look at the hub.
func TestTunnelProxyTellsADownHubFromARefusedToken(t *testing.T) {
	t.Setenv("TUNNEL_SERVICE_TOKEN_ID", "id.access")
	t.Setenv("TUNNEL_SERVICE_TOKEN_SECRET", "s3cret")
	var seen http.Header
	host := echoTunnel(t, 530, &seen)
	env := &module.Env{Stdin: strings.NewReader(""), Stdout: io.Discard, Stderr: io.Discard}
	err := proxy(context.Background(), env, []string{host})
	if err == nil || !strings.Contains(err.Error(), "530") || !strings.Contains(err.Error(), "is the hub on") || strings.Contains(err.Error(), "token") {
		t.Fatalf("%v", err)
	}
}
