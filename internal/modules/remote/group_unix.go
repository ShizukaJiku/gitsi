//go:build !windows

package remote

import (
	"os/exec"
	"syscall"
)

func detachWorker(c *exec.Cmd) { c.SysProcAttr = &syscall.SysProcAttr{Setsid: true} }

func configureTestWorker(*exec.Cmd) {}
func startGroup(c *exec.Cmd) (func() error, error) {
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	return c.Wait, c.Start()
}
func jobCommand(a startArgs) *exec.Cmd { return exec.Command("/bin/sh", "-c", a.Command) }
func stopGroup(c *exec.Cmd) bool {
	_ = syscall.Kill(-c.Process.Pid, syscall.SIGKILL)
	return false
}
