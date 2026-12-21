//go:build linux || darwin

package remote

import (
	"context"
	"os/exec"
	"path/filepath"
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
