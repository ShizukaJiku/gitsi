package app

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"

	"github.com/ShizukaJiku/gitsi/internal/procx"
)

// restartCode is how a process started by restart asks it for the next version, so there are never more than two processes however
// many updates come.
const restartCode = 75

// runChild runs gitsi in this terminal and returns its exit code (a variable in tests). It ends when this process does: whoever
// closes the one they started closes the command.
var runChild = func(args, env []string) (int, error) {
	exe, err := os.Executable() // the path, where the new version is now
	if err != nil {
		return 0, err
	}
	cmd := exec.Command(exe, args...)
	cmd.Env = env
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := procx.StartTied(cmd); err != nil {
		return 0, err
	}
	err = cmd.Wait()
	var xe *exec.ExitError
	if errors.As(err, &xe) {
		return xe.ExitCode(), nil
	}
	return 0, err
}

// restart runs the same command again with the version now on disk, and waits for it: Windows has no way to replace a process.
func restart(args []string, child bool, stderr io.Writer) int {
	if child {
		return restartCode
	}
	for {
		code, err := runChild(args, append(os.Environ(), restarterEnv+"=1", restartedEnv+"=1"))
		if err != nil {
			fmt.Fprintf(stderr, "gitsi: could not start again with the new version: %v\n", err)
			return 1
		}
		if code != restartCode {
			return code
		}
	}
}
