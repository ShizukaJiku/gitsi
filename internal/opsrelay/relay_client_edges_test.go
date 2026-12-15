package opsrelay

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net"
	"testing"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/localauth"
)

type loopbackConn struct{ net.Conn }

func (loopbackConn) RemoteAddr() net.Addr { return relayAddr("127.0.0.1:12345") }

type relayAddr string

func (a relayAddr) Network() string { return "tcp" }
func (a relayAddr) String() string  { return string(a) }

func relayClient(t *testing.T, r *Relay, nonce string, body []byte, signature string) (message, bool) {
	t.Helper()
	server, client := net.Pipe()
	defer client.Close()
	r.key = "test-key"
	go r.client(context.Background(), loopbackConn{server})
	_ = client.SetDeadline(time.Now().Add(time.Second))
	if nonce != "" {
		_, _ = fmt.Fprintf(client, `{"nonce":%q}`+"\n", nonce)
		var proof struct {
			Proof string `json:"proof"`
		}
		if err := json.NewDecoder(bufio.NewReader(client)).Decode(&proof); err != nil {
			return message{}, false
		}
		if signature == "<valid>" {
			signature = localauth.MAC(r.key, []byte(nonce), body)
		}
		_, _ = fmt.Fprintf(client, `{"body":%q,"mac":%q}`+"\n", base64.StdEncoding.EncodeToString(body), signature)
		var got message
		if err := json.NewDecoder(bufio.NewReader(client)).Decode(&got); err == nil {
			return got, true
		}
	}
	return message{}, false
}

func TestRelayClientRejectsInvalidNonceAndMAC(t *testing.T) {
	r := &Relay{}
	if got, ok := relayClient(t, r, "short", nil, ""); ok || got.T != "" {
		t.Fatalf("short nonce got %+v, ok=%v", got, ok)
	}
	got, ok := relayClient(t, r, "0123456789abcdef", []byte("request"), "wrong")
	if !ok || got.T != "denied" {
		t.Fatalf("bad MAC response = %+v, ok=%v", got, ok)
	}
}

func TestRelayClientReportsUnavailableAndBusy(t *testing.T) {
	body := []byte("request")
	r := &Relay{}
	got, ok := relayClient(t, r, "0123456789abcdef", body, "<valid>")
	if !ok || got.T != "unavailable" {
		t.Fatalf("no session response = %+v, ok=%v", got, ok)
	}
	s := &session{live: map[uint32]*call{}}
	for i := range maxConcurrent {
		s.live[uint32(i+1)] = &call{}
	}
	r.mu.Lock()
	r.sess = s
	r.mu.Unlock()
	got, ok = relayClient(t, r, "0123456789abcdef", body, "<valid>")
	if !ok || got.T != "busy" {
		t.Fatalf("busy response = %+v, ok=%v", got, ok)
	}
}
