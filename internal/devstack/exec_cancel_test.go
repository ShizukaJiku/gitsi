package devstack

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

// Cancelling stops what the tool started too (Maven runs under cmd.exe), with captured output and with a build log.
func TestCancellingExecStopsTheWholeTree(t *testing.T) {
	for _, logged := range []bool{false, true} {
		dir := t.TempDir()
		script, body, args := "child.sh", "sleep 3\necho x > marker\n", []string{"sh", "-c", "sh child.sh; true"}
		if runtime.GOOS == "windows" {
			script, body, args = "child.bat", "ping -n 4 127.0.0.1 >nul\r\necho x> marker\r\n", []string{"cmd.exe", "/d", "/c", "cmd", "/d", "/c", `.\child.bat`}
		}
		if err := os.WriteFile(filepath.Join(dir, script), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		var env map[string]string
		if logged {
			env = map[string]string{"GITSI_DEVSTACK_BUILD_LOG": filepath.Join(t.TempDir(), "build.log")}
		}
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		started := time.Now()
		_, err := Exec(ctx, dir, env, nil, args...)
		cancel()
		if took := time.Since(started); err == nil || took > 2500*time.Millisecond {
			t.Errorf("logged=%v: returned after %v with %v", logged, took, err)
		}
		time.Sleep(time.Until(started.Add(4500 * time.Millisecond)))
		if _, err := os.Stat(filepath.Join(dir, "marker")); !os.IsNotExist(err) {
			t.Errorf("logged=%v: the child ran to the end", logged)
		}
	}
}

// What a successful command leaves running (the hub gateway it starts) is not the command's to end.
func TestASuccessfulExecLeavesWhatItStartedRunning(t *testing.T) {
	dir := t.TempDir()
	script, body, args := "child.sh", "sleep 1\necho x > marker\n", []string{"sh", "-c", "sh child.sh >/dev/null 2>&1 &"}
	if runtime.GOOS == "windows" {
		script, body = "child.bat", "ping -n 2 127.0.0.1 >nul\r\necho x> marker\r\n"
		args = []string{"cmd.exe", "/d", "/c", "start", "/b", "cmd", "/d", "/c", `.\child.bat`, ">nul", "2>&1"}
	}
	if err := os.WriteFile(filepath.Join(dir, script), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Exec(context.Background(), dir, nil, nil, args...); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		if _, err := os.Stat(filepath.Join(dir, "marker")); err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("what the command started was ended with it")
		}
	}
}
