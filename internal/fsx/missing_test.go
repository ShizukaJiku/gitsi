package fsx

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// A missing file is retried a few times only (50 retries would take half a second).
func TestReadFileRetryGivesUpOnAMissingFile(t *testing.T) {
	start := time.Now()
	_, err := ReadFileRetry(filepath.Join(t.TempDir(), "absent"))
	if !os.IsNotExist(err) || time.Since(start) > 400*time.Millisecond {
		t.Fatalf("%v after %v", err, time.Since(start))
	}
}
