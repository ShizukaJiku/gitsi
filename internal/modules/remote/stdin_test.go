package remote

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/transport"
)

// stdinHub records what reaches the remote command's input.
type stdinHub struct {
	transport.Transport
	called bool
	input  string
}

func (h *stdinHub) Exec(context.Context, string, io.Writer, io.Writer) (int, error) { return 0, nil }

func (h *stdinHub) Call(_ context.Context, _ string, in io.Reader, _, _ io.Writer) (int, error) {
	h.called = true
	b, err := io.ReadAll(in)
	h.input = string(b)
	return 0, err
}

// What is piped into `gitsi run` is the remote command's input; without a pipe or a file there is none.
func TestRunForwardsARedirectedInput(t *testing.T) {
	hub := &stdinHub{}
	e, _ := env(t, nil)
	e.Transport = hub
	if err := runWith(t.Context(), e, []string{"x"}, nil); err != nil || hub.called {
		t.Fatalf("no input: %v, called %v", err, hub.called)
	}
	path := filepath.Join(t.TempDir(), "script.ps1")
	const script = "Write-Output \"quoted 'text'\"\n"
	if err := os.WriteFile(path, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	e.Stdin = f
	if err := runWith(t.Context(), e, []string{"x"}, nil); err != nil || hub.input != script {
		t.Fatalf("input %q: %v", hub.input, err)
	}
}
