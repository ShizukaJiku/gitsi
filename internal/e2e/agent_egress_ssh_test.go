package e2e

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/procx"
)

// TestAgentEgressThroughRealOpenSSH runs `agent chat` with the real binary on both sides and curl as the agent. The listed host is
// "localhost", which the hub dials; 127.0.0.1 is not listed and the edge dials it. The hub's list is what tells them apart.
func TestAgentEgressThroughRealOpenSSH(t *testing.T) {
	p := newAgentPair(t, map[string]any{"allow_egress": true, "audit": true})
	big := bytes.Repeat([]byte("0123456789abcdef"), 1<<17) // 2 MiB, more than a stream's window
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if data, _ := io.ReadAll(r.Body); len(data) > 0 {
			fmt.Fprintf(w, "got %d", len(data))
			return
		}
		_, _ = w.Write(big)
	}))
	defer server.Close()
	listed := strings.Replace(server.URL, "127.0.0.1", "localhost", 1)

	chat := func(args ...string) (int, string, string) {
		cmd := p.command(p.edgeHome, append([]string{"agent", "chat", "--", "curl.exe", "-sS", "--proxytunnel", "--noproxy", "", "--max-time", "60"}, args...)...)
		var out, errb bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &errb
		err := procx.Background(cmd).Run()
		var exit *exec.ExitError
		if err != nil && !errors.As(err, &exit) {
			t.Fatal(err)
		}
		return cmd.ProcessState.ExitCode(), out.String(), errb.String()
	}

	if code, _, errb := chat(listed); code != 10 || !strings.Contains(errb, "gitsi agent host add") {
		t.Fatalf("with an empty list: %d %s", code, errb)
	}
	if code, out, errb := p.hub(t, "agent", "host", "add", "localhost"); code != 0 {
		t.Fatalf("%d %s %s", code, out, errb)
	}
	if code, out, errb := chat(listed); code != 0 || out != string(big) {
		t.Fatalf("%d, %d bytes, %s", code, len(out), errb)
	}
	file := filepath.Join(t.TempDir(), "up")
	if err := os.WriteFile(file, big, 0o600); err != nil {
		t.Fatal(err)
	}
	if code, out, errb := chat("--data-binary", "@"+file, listed, "--next", "-sS", "--proxytunnel", "--noproxy", "", "-o", os.DevNull, "-w", " and %{http_code}", server.URL); code != 0 || out != fmt.Sprintf("got %d and 200", len(big)) {
		t.Fatalf("%d %.200q %s", code, out, errb)
	}

	server.Close() // now each side fails on its own, which tells who dialed
	if code, _, errb := chat(listed); code == 0 || !strings.Contains(errb, "the hub cannot reach localhost") {
		t.Fatalf("the hub must be the one that dials: %d %s", code, errb)
	}
	if code, _, errb := chat(server.URL); code == 0 || !strings.Contains(errb, "this machine could not reach 127.0.0.1") {
		t.Fatalf("the edge must be the one that dials: %d %s", code, errb)
	}
	log, _ := os.ReadFile(filepath.Join(p.hubHome, ".gitsi", "audit.log"))
	if !strings.Contains(string(log), "agent.host\tadd localhost") || !strings.Contains(string(log), "agent.egress\tedge=") {
		t.Fatalf("the hub's record:\n%s", log)
	}
}
