package gateway

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/hubclient"
	"github.com/ShizukaJiku/gitsi/internal/procx"
)

const edgeKeyPrefix = "ssh-key:"
const gatewayNamespace = "gitsi-gateway-v1"

func normalizeEdgeKey(publicKey string) (string, error) {
	fields := strings.Fields(publicKey)
	if len(publicKey) <= 8192 && len(fields) >= 2 && fields[0] == "ssh-ed25519" {
		blob, err := base64.StdEncoding.DecodeString(fields[1])
		// OpenSSH encodes the key type and the 32-byte public key as SSH strings.
		if err == nil && len(blob) == 51 && string(blob[:19]) == "\x00\x00\x00\x0bssh-ed25519\x00\x00\x00\x20" {
			return strings.Join(fields[:2], " "), nil
		}
	}
	return "", errors.New("expected a Gitsi Ed25519 OpenSSH public key")
}

func edgeProof(request message, challenge string) string {
	return request.Type + "\n" + request.ID + "\n" + request.Failure + "\n" + challenge
}

func (r *runtime) authenticateEdge(conn net.Conn, request message, edge string) string {
	r.mu.Lock()
	credential := r.state.Trusted[edge]
	r.mu.Unlock()
	key, paired := strings.CutPrefix(credential, edgeKeyPrefix)
	if !paired {
		if request.Key != "" && equal(credential, hash(request.Key)) {
			return credential
		}
		return ""
	}
	if request.Key != "" {
		return ""
	}
	challenge := rand.Text()
	if write(conn, message{Type: "challenge", ID: challenge}) != nil {
		return ""
	}
	proof, err := read(conn)
	if err != nil || proof.Type != "proof" || len(proof.Key) > 8192 {
		return ""
	}
	ctx, cancel := context.WithTimeout(r.ctx, 3*time.Second)
	defer cancel()
	if verifyEdgeProof(ctx, key, proof.Key, edgeProof(request, challenge)) {
		return credential
	}
	return ""
}

func verifyEdgeProof(ctx context.Context, key, signature, payload string) bool {
	dir, err := os.MkdirTemp("", "gitsi-gateway-proof-")
	if err != nil {
		return false
	}
	defer os.RemoveAll(dir)
	allowed := filepath.Join(dir, "allowed_signers")
	proof := filepath.Join(dir, "signature")
	if os.WriteFile(allowed, []byte("gitsi-edge "+key+"\n"), 0600) != nil ||
		os.WriteFile(proof, []byte(signature), 0600) != nil {
		return false
	}
	cmd := exec.CommandContext(ctx, "ssh-keygen", "-Y", "verify", "-f", allowed, "-I", "gitsi-edge", "-n", gatewayNamespace, "-s", proof)
	cmd.Stdin = strings.NewReader(payload)
	return procx.Background(cmd).Run() == nil
}

func (r *runtime) authenticateChannel(c *hubclient.Conn, request message) (message, error) {
	request.Key = r.opts.Token
	timer := time.AfterFunc(10*time.Second, func() { c.Close() })
	defer timer.Stop()
	if err := write(c.RW, request); err != nil {
		return message{}, err
	}
	reply, err := read(c.RW)
	if err != nil || reply.Type != "challenge" {
		return reply, err
	}
	if r.opts.IdentityFile == "" || !identifier.MatchString(reply.ID) {
		return message{}, errors.New("invalid gateway identity challenge")
	}
	ctx, cancel := context.WithTimeout(r.ctx, 4*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "ssh-keygen", "-Y", "sign", "-f", r.opts.IdentityFile, "-n", gatewayNamespace)
	cmd.Stdin = strings.NewReader(edgeProof(request, reply.ID))
	var signature bytes.Buffer
	cmd.Stdout = &signature
	if err := procx.Background(cmd).Run(); err != nil {
		return message{}, errors.New("could not sign gateway challenge with the Gitsi SSH identity")
	}
	if err := write(c.RW, message{Type: "proof", Key: signature.String()}); err != nil {
		return message{}, err
	}
	return read(c.RW)
}
