//go:build windows

package remote

import (
	"os/exec"
	"syscall"
	"testing"
)

func TestWindowsWorkerCommandLifecycleConfiguration(t *testing.T) {
	const breakAwayFromJob = 0x01000000
	worker := &exec.Cmd{}
	detachWorker(worker)
	if worker.SysProcAttr == nil || worker.SysProcAttr.CreationFlags&(breakAwayFromJob|createNoWindow) != breakAwayFromJob|createNoWindow {
		t.Fatalf("detached worker attributes = %+v", worker.SysProcAttr)
	}
	cmd := jobCommand(startArgs{Command: `Write-Output 'safe text'`})
	if cmd == nil || cmd.SysProcAttr == nil || cmd.SysProcAttr.CreationFlags&createNoWindow == 0 {
		t.Fatalf("worker command should use a hidden process: %+v", cmd)
	}
	if !stopGroup(cmd) {
		t.Fatal("Windows worker groups should be stopped when their owner exits")
	}
}

func testDetachWorker(c *exec.Cmd) {
	c.SysProcAttr = &syscall.SysProcAttr{CreationFlags: createNoWindow}
}
