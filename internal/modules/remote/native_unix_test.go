//go:build linux || darwin

package remote

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestPOSIXShellCommand(t *testing.T) {
	for _, platform := range []string{"linux", "darwin"} {
		d := t.TempDir()
		out, err := exec.Command("sh", "-c", shellCommand(platform, d, "printf ok; exit 7")).Output()
		if string(out) != "ok" || err == nil || err.(*exec.ExitError).ExitCode() != 7 {
			t.Fatal(string(out), err)
		}
		if out, err := exec.Command("sh", "-c", shellCommand(platform, d+"/missing", "true; echo bad")).Output(); err == nil || len(out) > 0 {
			t.Fatal("ran in wrong directory")
		}
	}
}
func TestNativeJobs(t *testing.T) {
	root := t.TempDir()
	a := startArgs{ID: "1234abcd", Cwd: root, Command: "printf hello; exit 7"}
	if _, err := nativeStart(root, a); err != nil {
		t.Fatal(err)
	}
	if r, err := nativeStart(root, a); err != nil || !r.Existing {
		t.Fatal(r, err)
	}
	deadline := time.Now().Add(4 * time.Second)
	for {
		c, err := nativeLogs(filepath.Join(root, a.ID), -3)
		if err != nil {
			t.Fatal(err)
		}
		if c.State == "exited" {
			if c.Exit != "7" || string(c.Data) != "llo" || c.Offset != 5 {
				t.Fatal(c)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal(c)
		}
		time.Sleep(10 * time.Millisecond)
	}
	a.ID = "abcd1234"
	a.Command = "sleep 15"
	if _, err := nativeStart(root, a); err != nil {
		t.Fatal(err)
	}
	if r, err := nativeStop(context.Background(), filepath.Join(root, a.ID)); err != nil || r.Outcome != "stopped" {
		t.Fatal(r, err)
	}
	if jobs, err := nativeList(root); err != nil || len(jobs) != 2 || jobs[1].State != "exited" {
		t.Fatal(jobs, err)
	}
	if c, err := nativeLogs(filepath.Join(root, a.ID), 0); err != nil || c.Exit != "137" { // as on a Windows hub
		t.Fatalf("a stopped job: %+v %v", c, err)
	}
}

// A job lasts while what its shell left behind goes on, and can be stopped until then.
func TestAJobLastsAsLongAsItsChildren(t *testing.T) {
	root := t.TempDir()
	a := startArgs{ID: "abcd1234", Cwd: root, Command: "sleep 60 & exit 0"}
	if _, err := nativeStart(root, a); err != nil {
		t.Fatal(err)
	}
	time.Sleep(700 * time.Millisecond)
	dir := filepath.Join(root, a.ID)
	if j, err := nativeJob(dir); err != nil || j.State != "running" {
		t.Fatal(j, err)
	}
	if r, err := nativeStop(t.Context(), dir); err != nil || r.Outcome != "stopped" {
		t.Fatal(r, err)
	}
	if j, err := nativeJob(dir); err != nil || j.Exit != "137" {
		t.Fatal(j, err)
	}
	a = startArgs{ID: "abcd1235", Cwd: root, Command: "(sleep 0.5; echo late) & exit 3"}
	if _, err := nativeStart(root, a); err != nil {
		t.Fatal(err)
	}
	dir = filepath.Join(root, a.ID)
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		c, err := nativeLogs(dir, 0)
		if err != nil || time.Now().After(deadline) {
			t.Fatal(c, err)
		}
		if c.State == "exited" {
			if c.Exit != "3" || string(c.Data) != "late\n" {
				t.Fatal(c)
			}
			return
		}
	}
}

// Stopping a job ends what its command started, not only the shell.
func TestStoppingAJobEndsItsWholeGroup(t *testing.T) {
	root := t.TempDir()
	a := startArgs{ID: "abcd1234", Cwd: root, Command: "sleep 60 & echo $! > child; wait"}
	if _, err := nativeStart(root, a); err != nil {
		t.Fatal(err)
	}
	child := 0
	for deadline := time.Now().Add(5 * time.Second); child == 0; time.Sleep(10 * time.Millisecond) {
		if b, _ := os.ReadFile(filepath.Join(root, "child")); strings.HasSuffix(string(b), "\n") {
			child, _ = strconv.Atoi(strings.TrimSpace(string(b)))
		} else if time.Now().After(deadline) {
			t.Fatal("the command did not start its child")
		}
	}
	t.Cleanup(func() { _ = syscall.Kill(child, syscall.SIGKILL) })
	if r, err := nativeStop(context.Background(), filepath.Join(root, a.ID)); err != nil || r.Outcome != "stopped" {
		t.Fatal(r, err)
	}
	// a zombie has ended: the tests' container has no init to reap it
	running := func() bool {
		if syscall.Kill(child, 0) != nil {
			return false
		}
		stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", child))
		return err != nil || !strings.Contains(string(stat), ") Z ")
	}
	for deadline := time.Now().Add(5 * time.Second); running(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the job's child outlived it")
		}
	}
}
