package doctor

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestSystemDepsExerciseMachineAdapters(t *testing.T) {
	d := SystemDeps()
	if _, err := d.LookPath("gitsi-command-that-does-not-exist"); err == nil {
		t.Fatal("LookPath unexpectedly found a nonexistent command")
	}
	if _, err := d.Output(context.Background(), "gitsi-command-that-does-not-exist"); err == nil {
		t.Fatal("Output unexpectedly ran a nonexistent command")
	}
	_ = d.Interfaces()

	p := filepath.Join(t.TempDir(), "present")
	if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !d.FileExists(p) || d.FileExists(filepath.Join(filepath.Dir(p), "missing")) {
		t.Fatal("FileExists did not distinguish present and missing paths")
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	conn, err := net.DialTimeout("tcp", ln.Addr().String(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	conn.Close()
	if err := d.Dial(ln.Addr().String(), time.Second); err != nil {
		t.Fatalf("Dial to a live local listener: %v", err)
	}
}
