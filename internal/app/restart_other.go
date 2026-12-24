//go:build !windows

package app

import (
	"fmt"
	"io"
	"os"
	"syscall"
)

// restart puts the version now on disk in the place of this process: the same PID, terminal and signals.
func restart(args []string, _ bool, stderr io.Writer) int {
	exe, err := os.Executable()
	if err == nil {
		err = syscall.Exec(exe, append([]string{exe}, args...), append(os.Environ(), restartedEnv+"=1"))
	}
	fmt.Fprintf(stderr, "gitsi: could not start again with the new version: %v\n", err)
	return 1
}
