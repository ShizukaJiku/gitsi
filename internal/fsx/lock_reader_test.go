package fsx

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// A program that only opens the lock file (an antivirus scanning it, the search indexer) is not a holder: taking the lock must
// still work, or update would say "another update is running" when none is.
func TestLockIgnoresAReaderOfTheFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), "x.lock")
	if err := os.WriteFile(p, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	reader, err := os.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	release, err := Lock(p, 0)
	if err != nil {
		t.Fatalf("a reader must not count as a holder: %v", err)
	}
	if _, err := Lock(p, 50*time.Millisecond); err != ErrLocked {
		t.Fatalf("the lock itself must still exclude: %v", err)
	}
	release()
}
