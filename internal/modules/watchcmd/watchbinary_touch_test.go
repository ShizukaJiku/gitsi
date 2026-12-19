package watchcmd

import (
	"context"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

// A binary rewritten with the same content is read once again, not at every tick for ever.
func TestWatchBinaryHashesATouchedFileOnce(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gitsi")
	if err := os.WriteFile(path, []byte("same"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := hashFile
	defer func() { hashFile = old }()
	var hashes atomic.Int64
	hashFile = func(p string) (string, error) { hashes.Add(1); return old(p) }
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); watchBinary(ctx, path, 5*time.Millisecond, func() {}) }()
	for hashes.Load() < 1 {
		time.Sleep(time.Millisecond)
	}
	later := time.Now().Add(time.Hour)
	if err := os.Chtimes(path, later, later); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	cancel()
	<-done
	if n := hashes.Load(); n != 2 {
		t.Fatalf("hashed %d times", n)
	}
}
