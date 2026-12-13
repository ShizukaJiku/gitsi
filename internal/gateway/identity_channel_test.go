package gateway

import (
	"context"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/hubclient"
)

func gatewayTestIdentity(t *testing.T) (string, string) {
	t.Helper()
	keygen, err := exec.LookPath("ssh-keygen")
	if err != nil {
		t.Skip("requires OpenSSH ssh-keygen")
	}
	path := filepath.Join(t.TempDir(), "edge")
	if out, err := exec.Command(keygen, "-q", "-t", "ed25519", "-N", "", "-f", path).CombinedOutput(); err != nil {
		t.Fatalf("generate gateway identity: %v: %s", err, out)
	}
	return path, keygen
}

func TestAuthenticateChannelSignsAndReturnsGatewayResult(t *testing.T) {
	identity, keygen := gatewayTestIdentity(t)
	public, err := exec.Command(keygen, "-y", "-f", identity).Output()
	if err != nil {
		t.Fatal(err)
	}
	key, err := normalizeEdgeKey(string(public))
	if err != nil {
		t.Fatal(err)
	}
	edge, hub := net.Pipe()
	defer edge.Close()
	defer hub.Close()
	r := &runtime{opts: Options{Token: "control-token", IdentityFile: identity}, ctx: t.Context()}
	serverErr := make(chan error, 1)
	go func() {
		request, err := read(hub)
		if err != nil {
			serverErr <- err
			return
		}
		if request.Key != "control-token" || request.Type != "attach" || request.ID != "stream-1" {
			serverErr <- errors.New("unexpected authenticated request")
			return
		}
		if err := write(hub, message{Type: "challenge", ID: "nonce-1"}); err != nil {
			serverErr <- err
			return
		}
		proof, err := read(hub)
		if err != nil {
			serverErr <- err
			return
		}
		if proof.Type != "proof" || len(proof.Key) == 0 || !verifyEdgeProof(t.Context(), key, proof.Key, edgeProof(request, "nonce-1")) {
			serverErr <- errors.New("invalid signed challenge")
			return
		}
		serverErr <- write(hub, message{Type: "ok", ID: request.ID})
	}()
	got, err := r.authenticateChannel(&hubclient.Conn{RW: edge}, message{Type: "attach", ID: "stream-1"})
	if err != nil || got.Type != "ok" || got.ID != "stream-1" {
		t.Fatalf("authenticateChannel = %+v, %v", got, err)
	}
	if err := <-serverErr; err != nil {
		t.Fatal(err)
	}
}

func TestAuthenticateChannelRejectsBadChallengeAndSigningIdentity(t *testing.T) {
	for _, tc := range []struct {
		name, challenge string
		identity        string
		want            string
	}{
		{"challenge type", "bad-type", "unused", ""},
		{"invalid challenge id", "bad id", "unused", "invalid gateway identity challenge"},
		{"missing identity", "nonce-1", "", "invalid gateway identity challenge"},
		{"sign failure", "nonce-1", "missing-identity", "could not sign gateway challenge"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			edge, hub := net.Pipe()
			defer edge.Close()
			defer hub.Close()
			go func() {
				_, _ = read(hub)
				kind := "challenge"
				if tc.name == "challenge type" {
					kind = "accepted"
				}
				_ = write(hub, message{Type: kind, ID: tc.challenge})
			}()
			r := &runtime{opts: Options{Token: "token", IdentityFile: tc.identity}, ctx: t.Context()}
			_, err := r.authenticateChannel(&hubclient.Conn{RW: edge}, message{Type: "attach"})
			if tc.want == "" {
				if err != nil {
					t.Fatalf("unexpected error for non-challenge reply: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestAuthenticateChannelReturnsReadAndWriteFailures(t *testing.T) {
	edge, hub := net.Pipe()
	hub.Close()
	r := &runtime{opts: Options{Token: "token"}, ctx: context.Background()}
	if _, err := r.authenticateChannel(&hubclient.Conn{RW: edge}, message{Type: "attach"}); err == nil {
		t.Fatal("write to closed channel succeeded")
	}
	edge.Close()
}

func TestAuthenticateEdgeAcceptsLegacySecretAndPairedSSHProof(t *testing.T) {
	legacy := &runtime{state: state{Trusted: map[string]string{"edge-a": hash("legacy-secret")}}}
	request := message{Type: "register", ID: "stream-1", Key: "legacy-secret"}
	if got := legacy.authenticateEdge(nil, request, "edge-a"); got != hash("legacy-secret") {
		t.Fatalf("legacy credential = %q", got)
	}
	request.Key = "wrong-secret"
	if got := legacy.authenticateEdge(nil, request, "edge-a"); got != "" {
		t.Fatalf("wrong legacy credential accepted: %q", got)
	}

	identity, keygen := gatewayTestIdentity(t)
	public, err := os.ReadFile(identity + ".pub")
	if err != nil {
		t.Fatal(err)
	}
	key, err := normalizeEdgeKey(string(public))
	if err != nil {
		t.Fatal(err)
	}
	paired := &runtime{
		ctx:   t.Context(),
		state: state{Trusted: map[string]string{"edge-a": edgeKeyPrefix + key}},
	}
	server, client := net.Pipe()
	defer server.Close()
	defer client.Close()
	result := make(chan string, 1)
	go func() { result <- paired.authenticateEdge(server, message{Type: "register", ID: "stream-2"}, "edge-a") }()
	challenge, err := read(client)
	if err != nil || challenge.Type != "challenge" || challenge.ID == "" {
		t.Fatalf("challenge = %+v, %v", challenge, err)
	}
	proof := exec.Command(keygen, "-Y", "sign", "-f", identity, "-n", gatewayNamespace)
	proof.Stdin = strings.NewReader(edgeProof(message{Type: "register", ID: "stream-2"}, challenge.ID))
	signature, err := proof.Output()
	if err != nil {
		t.Fatal(err)
	}
	if err := write(client, message{Type: "proof", Key: string(signature)}); err != nil {
		t.Fatal(err)
	}
	if got := <-result; got != edgeKeyPrefix+key {
		t.Fatalf("paired credential = %q", got)
	}
}
