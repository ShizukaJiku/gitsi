//go:build !windows

package remote

import (
	"os/exec"
	"syscall"

	"github.com/ShizukaJiku/gitsi/internal/procx"
)

var detachWorker = func(c *exec.Cmd) { procx.Outlive(c) }

func startGroup(c *exec.Cmd) (func() error, error) {
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	return c.Wait, c.Start()
}
func jobCommand(a startArgs) *exec.Cmd { return exec.Command("/bin/sh", "-c", a.Command) }
func stopGroup(c *exec.Cmd) bool {
	_ = syscall.Kill(-c.Process.Pid, syscall.SIGKILL)
	return false
}
