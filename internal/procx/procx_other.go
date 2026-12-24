//go:build !windows

package procx

import (
	"os/exec"
	"sync"
	"syscall"
)

// Flags are the creation flags Background adds (none outside Windows: there are no console windows to hide).
const Flags = 0

func hide(*exec.Cmd) {}

func startGroup(cmd *exec.Cmd) (func(), func(), error) {
	stop, err := startTree(cmd)
	return stop, func() {}, err // nothing ends a Unix process group but stop
}

// detach gives the child its own session: neither a Ctrl+C nor the closing of the terminal reaches it.
func detach(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setsid = true
}

func outlive(cmd *exec.Cmd) { detach(cmd) }

func startTied(cmd *exec.Cmd) error { return cmd.Start() }

func startTree(cmd *exec.Cmd) (func(), error) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true // its own process group, which its descendants inherit: the group is what stop ends
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	var once sync.Once
	return func() { once.Do(func() { _ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }) }, nil
}
