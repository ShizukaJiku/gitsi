//go:build windows

package procx

import (
	"errors"
	"os/exec"
	"testing"
)

func TestStartTreeWrapperAndJobFailurePaths(t *testing.T) {
	cmd := exec.Command("cmd.exe", "/c", "ping -n 30 127.0.0.1 >nul")
	stop, err := StartTree(cmd)
	if err != nil {
		t.Fatalf("StartTree: %v", err)
	}
	stop()
	if err := cmd.Wait(); err == nil {
		t.Fatal("stopping the owned process tree should terminate its child")
	}

	if _, err := newTree(exec.Command("gitsi-test-command-that-does-not-exist"), jobObjectLimitKillOnJobClose); !errors.Is(err, exec.ErrNotFound) {
		t.Fatalf("newTree start failure = %v", err)
	}
	if got := (&tree{job: ^uintptr(0)}).active(); got != -1 {
		t.Fatalf("active count for an invalid job = %d, want -1", got)
	}
}
