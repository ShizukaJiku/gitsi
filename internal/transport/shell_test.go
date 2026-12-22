package transport

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/fault"
)

// Shell asks for a terminal and gives the hub no command, so the hub starts its user's shell; the shell's exit code comes back.
func TestShellOpensTheHubsOwnShell(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("uses a .cmd")
	}
	bin := filepath.Join(t.TempDir(), "ssh.cmd")
	if err := os.WriteFile(bin, []byte("@echo off\r\necho %*\r\nexit /b 3\r\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	s := &SSHExec{Host: "192.0.2.1", User: "ana", Binary: bin}
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // Ctrl+C belongs to the shell: it does not end ssh
	var out, errb bytes.Buffer
	code, err := s.Shell(ctx, strings.NewReader(""), &out, &errb)
	if err != nil || code != 3 || !strings.HasSuffix(strings.TrimSpace(out.String()), "-t -- ana@192.0.2.1") {
		t.Fatalf("code %d, err %v, args %q", code, err, out.String())
	}
}

func TestShellExplainsWhySSHFailed(t *testing.T) {
	s := newSSH(fakeSSH(t, "Permission denied (publickey).", 255))
	var out, errb bytes.Buffer
	_, err := s.Shell(context.Background(), nil, &out, &errb)
	if fe, ok := fault.As(err); !ok || fe.Kind != fault.Auth {
		t.Fatalf("%v", err)
	}
}
