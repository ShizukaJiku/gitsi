package transport

import (
	"context"
	"os/exec"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/fault"
)

func TestSSHTunnelDiagnosticsAndUnstartedLifecycle(t *testing.T) {
	var stderr lockedBuffer
	_, _ = stderr.Write([]byte("Permission denied (publickey)."))
	tunnel := &sshTunnel{cmd: exec.Command("unused"), stop: func() {}, stderr: &stderr, s: &SSHExec{Host: "hub.example", KeyFile: "key"}}
	if fe := tunnel.Fault(); fe == nil || fe.Kind != fault.Auth || !strings.Contains(fe.Hint, "key") {
		t.Fatalf("tunnel fault = %+v", fe)
	}
	if err := tunnel.Wait(); err == nil || !strings.Contains(err.Error(), "not started") {
		t.Fatalf("waiting on an unstarted tunnel = %v", err)
	}
	if err := tunnel.Close(); err != nil {
		t.Fatalf("closing an unstarted tunnel = %v", err)
	}
	if fe := (&sshTunnel{s: &SSHExec{}, stderr: &lockedBuffer{}}).Fault(); fe != nil {
		t.Fatalf("unrecognized tunnel stderr gave a fault: %v", fe)
	}
}

func TestForwardRejectsInvalidInputBeforeStartingSSH(t *testing.T) {
	s := &SSHExec{}
	if _, err := s.Forward(context.Background(), nil); err == nil || !strings.Contains(err.Error(), "no tunnels to open") {
		t.Fatalf("empty forwarding request = %v", err)
	}
}
