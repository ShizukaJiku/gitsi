//go:build !windows

package app

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
)

// Restarting keeps the process: its PID, so whoever started it can still end it.
func TestRestartTakesTheSameProcess(t *testing.T) {
	if os.Getenv(restartedEnv) == "1" {
		fmt.Println("pid", os.Getpid())
		return
	}
	args := []string{"-test.run=^TestRestartTakesTheSameProcess$"}
	if os.Getenv("APP_RESTART") == "1" {
		fmt.Println("pid", os.Getpid())
		os.Exit(restart(args, false, os.Stderr))
	}
	cmd := exec.Command(os.Args[0], args...)
	cmd.Env = append(os.Environ(), "APP_RESTART=1")
	out, err := cmd.CombinedOutput()
	if n := strings.Count(string(out), fmt.Sprintf("pid %d\n", cmd.Process.Pid)); err != nil || n != 2 {
		t.Fatalf("%v, %d times the same PID\n%s", err, n, out)
	}
}
