package e2e

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/procx"
	"github.com/ShizukaJiku/gitsi/internal/version"
)

// buildGitsi builds gitsi the way scripts/build.ps1 publishes it: with -trimpath and with commit and date in -ldflags. That way
// the test binary announces its version just like the published one ("X.Y.Z (commit ..., built ...)"), and a defect that only
// shows up with that data (comparing versions, showing them) surfaces here and not on real machines.
func buildGitsi(t *testing.T, out string) {
	t.Helper()
	buildGitsiVersion(t, out, version.Version)
}

func buildGitsiVersion(t *testing.T, out, number string) {
	t.Helper()
	ld := "-X github.com/ShizukaJiku/gitsi/internal/version.Version=" + number + " -X github.com/ShizukaJiku/gitsi/internal/version.Commit=e2e0000 -X github.com/ShizukaJiku/gitsi/internal/version.Date=" + time.Now().Format("2006-01-02")
	if b, err := procx.Background(exec.Command("go", "build", "-trimpath", "-ldflags", ld, "-o", out, "github.com/ShizukaJiku/gitsi/cmd/gitsi")).CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, b)
	}
}

// relaySource is a ProxyCommand that stands in for a tunnel's client: it connects to the address it is given, records the host
// ssh asked for (%h) and copies stdin and stdout to that connection.
const relaySource = `package main

import (
	"io"
	"net"
	"os"
)

func main() {
	c, err := net.Dial("tcp", os.Args[1])
	if err != nil {
		os.Exit(1)
	}
	if f, err := os.OpenFile(os.Args[3], os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
		f.WriteString(os.Args[2] + "\n")
		f.Close()
	}
	go func() { io.Copy(c, os.Stdin); c.(*net.TCPConn).CloseWrite() }()
	io.Copy(os.Stdout, c)
}
`

// buildTCPRelay builds relaySource in dir and returns the executable.
func buildTCPRelay(t *testing.T, dir string) string {
	t.Helper()
	src := filepath.Join(dir, "relay")
	if err := os.MkdirAll(src, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "main.go"), []byte(relaySource), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "go.mod"), []byte("module relay\n\ngo 1.22\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	exe := filepath.Join(dir, "relay.exe")
	cmd := procx.Background(exec.Command("go", "build", "-o", exe, "."))
	cmd.Dir = src
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go build relay: %v\n%s", err, b)
	}
	return exe
}
