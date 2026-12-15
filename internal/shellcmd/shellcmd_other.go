//go:build !windows

package shellcmd

import (
	"errors"
	"os/exec"
)

func cmdCommand(string) (*exec.Cmd, error) {
	return nil, errors.New("cmd is only available on Windows")
}

func posixCommand(path, script string) *exec.Cmd { return exec.Command(path, "-c", script) }

// fromOEM: there is no OEM code page outside Windows.
func fromOEM(p []byte) []byte { return p }
