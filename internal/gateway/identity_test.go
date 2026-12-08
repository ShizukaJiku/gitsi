package gateway

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestEdgeProofIsBoundToKeyAndRequest(t *testing.T) {
	keygen, err := exec.LookPath("ssh-keygen")
	if err != nil {
		t.Skip("requires OpenSSH ssh-keygen")
	}
	keyPath := filepath.Join(t.TempDir(), "edge")
	if output, err := exec.Command(keygen, "-q", "-t", "ed25519", "-N", "", "-f", keyPath).CombinedOutput(); err != nil {
		t.Fatalf("generate test SSH key: %v: %s", err, output)
	}
	public, err := os.ReadFile(keyPath + ".pub")
	if err != nil {
		t.Fatal(err)
	}
	key, err := normalizeEdgeKey(string(public))
	if err != nil {
		t.Fatal(err)
	}
	request := message{Type: "attach", ID: "stream-one"}
	payload := edgeProof(request, "nonce-one")
	sign := exec.Command(keygen, "-Y", "sign", "-f", keyPath, "-n", gatewayNamespace)
	sign.Stdin = strings.NewReader(payload)
	signature, err := sign.Output()
	if err != nil {
		t.Fatal(err)
	}
	if !verifyEdgeProof(t.Context(), key, string(signature), payload) {
		t.Fatal("the SSH proof for this connection was rejected")
	}
	for _, changed := range []string{
		edgeProof(request, "nonce-two"),
		edgeProof(message{Type: "attach", ID: "stream-two"}, "nonce-one"),
		edgeProof(message{Type: "register", ID: "stream-one"}, "nonce-one"),
	} {
		if verifyEdgeProof(t.Context(), key, string(signature), changed) {
			t.Fatalf("a signed proof was accepted for a different request: %q", changed)
		}
	}
}
