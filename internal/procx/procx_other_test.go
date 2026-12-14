//go:build !windows

package procx

import (
	"errors"
	"os/exec"
	"testing"
)

func TestNonWindowsProcessHelpersAndTreeLifetime(t *testing.T) {
	if Flags != 0 {
		t.Fatalf("non-Windows process flags = %#x", Flags)
	}
	Background(exec.Command("true"))
	Detached(exec.Command("true"))

	cmd := exec.Command("sh", "-c", "sleep 30")
	stop, err := StartTree(cmd)
	if err != nil {
		t.Fatal(err)
	}
	stop()
	stop()
	if err := cmd.Wait(); err == nil {
		t.Fatal("stopped process exited successfully")
	}

	if _, err := StartTree(exec.Command("gitsi-test-command-that-does-not-exist")); err == nil || errors.Is(err, exec.ErrNotFound) == false {
		t.Fatalf("missing process returned %v", err)
	}
}
