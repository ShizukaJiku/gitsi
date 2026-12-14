package transport

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
)

func TestForwardReportsSSHStartFailureAfterTracingRequest(t *testing.T) {
	var traces []string
	s := &SSHExec{
		Host:   "hub.example",
		User:   "edge",
		Binary: filepath.Join(t.TempDir(), "missing-ssh"),
		Trace:  func(line string) { traces = append(traces, line) },
	}
	if _, err := s.Forward(context.Background(), []Forward{{LocalPort: 5000, RemotePort: 22}}); err == nil {
		t.Fatal("forwarding started without an SSH executable")
	}
	if len(traces) != 1 || !strings.Contains(traces[0], "ssh -L edge@hub.example") || !strings.Contains(traces[0], "127.0.0.1:5000->22") {
		t.Fatalf("forward trace = %q", traces)
	}
}
