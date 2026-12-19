package devstack

import (
	"os"
	"path/filepath"
	"testing"
)

// processes.log rotates like the other logs.
func TestProcessLogRotates(t *testing.T) {
	old := maxTraceLog
	defer func() { maxTraceLog = old }()
	maxTraceLog = 100
	trace := &processTrace{path: filepath.Join(t.TempDir(), "processes.log")}
	for range 10 {
		trace.write("start process=git")
	}
	now, err := os.Stat(trace.path)
	if _, rotated := os.Stat(trace.path + ".1"); err != nil || rotated != nil || now.Size() > 200 {
		t.Fatalf("%v %v", err, rotated)
	}
}
