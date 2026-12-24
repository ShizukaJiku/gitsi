package remote

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/fsx"
)

func writeNativeMeta(t *testing.T, dir string, j Job) {
	t.Helper()
	b, err := json.Marshal(j)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "meta.json"), b, 0600); err != nil {
		t.Fatal(err)
	}
}

func TestNativeListAndJobStates(t *testing.T) {
	root := t.TempDir()
	if _, err := nativeList(filepath.Join(root, "missing")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing list: %v", err)
	}
	for _, id := range []string{"11111111", "22222222", "33333333", "bad"} {
		if err := os.Mkdir(filepath.Join(root, id), 0700); err != nil {
			t.Fatal(err)
		}
	}
	writeNativeMeta(t, filepath.Join(root, "11111111"), Job{Started: "2024-01-01T00:00:00Z", Exe: "older"})
	writeNativeMeta(t, filepath.Join(root, "22222222"), Job{Started: "2025-01-01T00:00:00Z", Exe: "newer"})
	writeNativeMeta(t, filepath.Join(root, "33333333"), Job{Started: "2023-01-01T00:00:00Z"})
	if err := os.WriteFile(filepath.Join(root, "33333333", "exit"), []byte("9"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "22222222", "meta.json"), []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	jobs, err := nativeList(root)
	if err != nil || len(jobs) != 2 || jobs[0].ID != "33333333" || jobs[0].State != "exited" || jobs[0].Exit != "9" || jobs[1].ID != "11111111" || jobs[1].State != "lost" {
		t.Fatalf("jobs = %#v, err=%v", jobs, err)
	}
	if _, err := nativeJob(filepath.Join(root, "22222222")); err == nil {
		t.Fatal("malformed metadata accepted")
	}

	running := filepath.Join(root, "11111111")
	release, err := fsx.Lock(filepath.Join(running, "running"), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	j, err := nativeJob(running)
	release()
	if err != nil || j.State != "running" || j.ID != "11111111" {
		t.Fatalf("running job = %#v, %v", j, err)
	}
}

func TestNativeLogsOffsetsAndStopOutcomes(t *testing.T) {
	root := t.TempDir()
	if c, err := nativeLogs(filepath.Join(root, "missing"), 0); err != nil || !c.NoJob {
		t.Fatalf("missing logs: %#v %v", c, err)
	}
	dir := filepath.Join(root, "1234abcd")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	writeNativeMeta(t, dir, Job{Started: "2025-01-01T00:00:00Z"})
	if r, err := nativeStop(context.Background(), dir); err != nil || r.Outcome != "not-running" {
		t.Fatalf("lost stop = %#v %v", r, err)
	}
	if err := os.WriteFile(filepath.Join(dir, "exit"), []byte("0"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "out.log"), []byte("abcdef"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		offset, wantOffset int64
		want               string
	}{{-2, 6, "ef"}, {99, 6, ""}, {2, 6, "cdef"}} {
		c, err := nativeLogs(dir, tc.offset)
		if err != nil || c.State != "exited" || c.Exit != "0" || c.Offset != tc.wantOffset || string(c.Data) != tc.want {
			t.Fatalf("logs(%d) = %#v, %v", tc.offset, c, err)
		}
	}
	if err := os.Remove(filepath.Join(dir, "out.log")); err != nil {
		t.Fatal(err)
	}
	if _, err := nativeLogs(dir, 0); err == nil {
		t.Fatal("missing native log accepted")
	}
}

func TestNativeStopRunningWriteFailureAndCanceledWait(t *testing.T) {
	root := t.TempDir()
	for _, failWrite := range []bool{true, false} {
		dir := filepath.Join(root, map[bool]string{true: "11111111", false: "22222222"}[failWrite])
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
		writeNativeMeta(t, dir, Job{})
		release, err := fsx.Lock(filepath.Join(dir, "running"), time.Second)
		if err != nil {
			t.Fatal(err)
		}
		if failWrite {
			if err := os.Mkdir(filepath.Join(dir, "stop"), 0700); err != nil {
				t.Fatal(err)
			}
		}
		ctx, cancel := context.WithCancel(context.Background())
		if !failWrite {
			cancel()
		}
		_, err = nativeStop(ctx, dir)
		cancel()
		release()
		if failWrite && err == nil {
			t.Fatal("stop marker write failure was ignored")
		}
		if !failWrite && !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled stop = %v", err)
		}
	}
}

func TestNativeStopPollsUntilDoneOrMetadataError(t *testing.T) {
	for _, corruptMeta := range []bool{false, true} {
		dir := filepath.Join(t.TempDir(), "1234abcd")
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
		writeNativeMeta(t, dir, Job{})
		release, err := fsx.Lock(filepath.Join(dir, "running"), time.Second)
		if err != nil {
			t.Fatal(err)
		}
		type result struct {
			value stopResult
			err   error
		}
		done := make(chan result, 1)
		go func() {
			v, e := nativeStop(context.Background(), dir)
			done <- result{v, e}
		}()
		deadline := time.Now().Add(2 * time.Second)
		for {
			if _, err := os.Stat(filepath.Join(dir, "stop")); err == nil {
				break
			}
			if time.Now().After(deadline) {
				release()
				t.Fatal("stop marker was not written")
			}
			time.Sleep(time.Millisecond)
		}
		if corruptMeta {
			if err := os.WriteFile(filepath.Join(dir, "meta.json"), []byte("{"), 0600); err != nil {
				release()
				t.Fatal(err)
			}
		} else {
			release()
		}
		select {
		case got := <-done:
			if corruptMeta && got.err == nil {
				t.Fatal("metadata error during poll was ignored")
			}
			if !corruptMeta && (got.err != nil || got.value.Outcome != "stopped") {
				t.Fatalf("completed stop = %#v, %v", got.value, got.err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("nativeStop did not finish")
		}
	}
}

func TestJobWorkerRejectsInvalidInputAndHeldLock(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	run := func(input, dir string) {
		t.Helper()
		cmd := exec.Command(self, "__job_worker")
		cmd.Stdin = strings.NewReader(input)
		cmd.Dir = dir
		if err := cmd.Run(); err == nil {
			t.Fatal("invalid worker request succeeded")
		} else {
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != 1 {
				t.Fatalf("worker exit = %v", err)
			}
		}
	}
	run("not json", t.TempDir())
	run(`{"id":"invalid","command":"true"}`, t.TempDir())

	dir := t.TempDir()
	release, err := fsx.Lock(filepath.Join(dir, "running"), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	run(`{"id":"1234abcd","command":"true"}`, dir)
	release()
}

func TestNativeStartRejectsRootAndReturnsExistingJob(t *testing.T) {
	file := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(file, []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := nativeStart(file, startArgs{ID: "1234abcd", Command: "true"}); err == nil {
		t.Fatal("file root accepted")
	}
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "1234abcd"), 0700); err != nil {
		t.Fatal(err)
	}
	got, err := nativeStart(root, startArgs{ID: "1234abcd", Command: "true"})
	if err != nil || got.ID != "1234abcd" || !got.Existing {
		t.Fatalf("existing start = %#v, %v", got, err)
	}
}

func TestNativeStartRunsAndRecordsJob(t *testing.T) {
	allowRunnerJobNesting(t)
	root := t.TempDir()
	command := "printf hello; exit 7"
	if runtime.GOOS == "windows" {
		command = "Write-Output 'hello'; exit 7"
	}
	a := startArgs{ID: "89abcdef", Cwd: root, Command: command}
	if got, err := nativeStart(root, a); err != nil || got.ID != a.ID || got.Existing {
		t.Fatalf("start = %#v, %v", got, err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		job, err := nativeJob(filepath.Join(root, a.ID))
		if err != nil {
			t.Fatal(err)
		}
		if job.State == "exited" {
			if job.Exit != "7" {
				t.Fatalf("exit = %q", job.Exit)
			}
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	job, err := nativeJob(filepath.Join(root, a.ID))
	t.Fatalf("job did not exit: %#v, %v", job, err)
}

func TestNativeStartedJobCanBeStopped(t *testing.T) {
	allowRunnerJobNesting(t)
	root := t.TempDir()
	command := "sleep 30"
	if runtime.GOOS == "windows" {
		command = "Start-Sleep -Seconds 30"
	}
	a := startArgs{ID: "fedcba98", Cwd: root, Command: command}
	if _, err := nativeStart(root, a); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	got, err := nativeStop(ctx, filepath.Join(root, a.ID))
	if err != nil || got.Outcome != "stopped" {
		t.Fatalf("stop = %#v, %v", got, err)
	}
	job, err := nativeJob(filepath.Join(root, a.ID))
	if err != nil || job.State != "exited" {
		t.Fatalf("stopped job = %#v, %v", job, err)
	}
}

func allowRunnerJobNesting(t *testing.T) {
	t.Helper()
	old := detachWorker
	detachWorker = testDetachWorker
	t.Cleanup(func() { detachWorker = old })
}

// Another query that looks at a finished job at the same time holds its lock for an instant: the job is not running for that.
func TestAFinishedJobIsNotRunningWhileAnotherQueryLooksAtIt(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "0123abcd")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string]string{"meta.json": `{"exe":"go"}`, "exit": "0"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	release, err := fsx.Lock(filepath.Join(dir, "running"), 0)
	if err != nil {
		t.Fatal(err)
	}
	time.AfterFunc(5*time.Millisecond, release)
	if j, err := nativeJob(dir); err != nil || j.State != "exited" {
		t.Fatalf("%+v %v", j, err)
	}
}
