//go:build !windows

package procx

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"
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

// Stopping a tree ends what the child started, also when the child itself already ended.
func TestStartTreeStopsTheGrandchildren(t *testing.T) {
	for _, script := range []string{"sleep 60 & echo $!; wait", "sleep 60 >/dev/null 2>&1 & echo $!"} {
		cmd := exec.Command("sh", "-c", script)
		out, err := cmd.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		stop, err := StartTree(cmd)
		if err != nil {
			t.Fatal(err)
		}
		var grandchild int
		if _, err := fmt.Fscan(out, &grandchild); err != nil || grandchild <= 0 {
			stop()
			t.Fatalf("%q: no grandchild: %v", script, err)
		}
		stop()
		_ = cmd.Wait()
		deadline := time.Now().Add(5 * time.Second)
		for running(grandchild) {
			if time.Now().After(deadline) {
				t.Fatalf("%q: the grandchild outlived the tree", script)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
}

// running tells a live process from a zombie nobody reaps (the tests' container has no init).
func running(pid int) bool {
	if syscall.Kill(pid, 0) != nil {
		return false
	}
	stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	return err != nil || !strings.Contains(string(stat), ") Z ")
}
