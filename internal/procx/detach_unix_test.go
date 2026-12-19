//go:build !windows

package procx

import (
	"os/exec"
	"syscall"
	"testing"
)

// What keeps running on its own must not die with a Ctrl+C or the closing of the terminal that started it.
func TestDetachedLeavesTheTerminalsProcessGroup(t *testing.T) {
	cmd := Detached(exec.Command("sleep", "30"))
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	group, err := syscall.Getpgid(cmd.Process.Pid)
	if err != nil || group == syscall.Getpgrp() {
		t.Fatalf("process group %d, ours %d, %v", group, syscall.Getpgrp(), err)
	}
}
