//go:build !windows

package remote

import (
	"os/exec"
	"syscall"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/procx"
)

var detachWorker = func(c *exec.Cmd) { procx.Outlive(c) }

func startGroup(c *exec.Cmd) (func() error, error) {
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	adoptOrphans()
	if err := c.Start(); err != nil {
		return nil, err
	}
	return func() error {
		exit := c.Wait()
		// as on Windows: the job lasts while anything its shell started goes on
		for {
			for { // the ones that ended and are this process's to bury still count as the group
				if pid, err := syscall.Wait4(-c.Process.Pid, nil, syscall.WNOHANG, nil); pid <= 0 && err != syscall.EINTR {
					break
				}
			}
			if syscall.Kill(-c.Process.Pid, 0) != nil {
				return exit
			}
			time.Sleep(100 * time.Millisecond)
		}
	}, nil
}
func jobCommand(a startArgs) *exec.Cmd { return exec.Command("/bin/sh", "-c", a.Command) }
func stopGroup(c *exec.Cmd) bool {
	_ = syscall.Kill(-c.Process.Pid, syscall.SIGKILL)
	return false
}
