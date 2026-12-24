package remote

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/fsx"
)

func nativeList(root string) ([]Job, error) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, err
	}
	jobs := []Job{}
	for _, e := range entries {
		if !e.IsDir() || !jobIDRe.MatchString(e.Name()) {
			continue
		}
		j, err := nativeJob(filepath.Join(root, e.Name()))
		if err == nil {
			jobs = append(jobs, j)
		}
	}
	sort.SliceStable(jobs, func(i, j int) bool { return startOf(jobs[i]).Before(startOf(jobs[j])) })
	return jobs, nil
}

func nativeJob(dir string) (Job, error) {
	var j Job
	data, err := os.ReadFile(filepath.Join(dir, "meta.json"))
	if os.IsNotExist(err) {
		return legacyJob(dir)
	}
	if err != nil {
		return j, err
	}
	if err = json.Unmarshal(data, &j); err != nil {
		return j, err
	}
	j.ID = filepath.Base(dir)
	// another query holds the lock for an instant: only one that stays taken is the job's
	release, err := fsx.Lock(filepath.Join(dir, "running"), 10*time.Millisecond)
	if errors.Is(err, fsx.ErrLocked) {
		j.State = "running"
		return j, nil
	}
	if err != nil {
		return j, err
	}
	defer release()
	b, err := os.ReadFile(filepath.Join(dir, "exit"))
	if os.IsNotExist(err) {
		j.State = "lost"
		return j, nil
	}
	j.State = "exited"
	j.Exit = string(b)
	return j, err
}

func nativeLogs(dir string, offset int64) (logChunk, error) {
	j, err := nativeJob(dir)
	if os.IsNotExist(err) {
		return logChunk{NoJob: true}, nil
	}
	if err != nil {
		return logChunk{}, err
	}
	legacy := isLegacyJob(dir)
	f, err := os.Open(filepath.Join(dir, "out.log"))
	if legacy && os.IsNotExist(err) {
		return logChunk{State: j.State, Exit: j.Exit, Offset: offset}, nil
	}
	if err != nil {
		return logChunk{}, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return logChunk{}, err
	}
	if offset < 0 {
		offset = max(0, st.Size()+offset)
	}
	if legacy && offset > st.Size() {
		offset = 0
	}
	offset = min(offset, st.Size())
	b, err := io.ReadAll(io.NewSectionReader(f, offset, 1<<20))
	return logChunk{State: j.State, Exit: j.Exit, Offset: offset + int64(len(b)), Data: b}, err
}

// Only the supervisor that owns the child can stop it. Never signal a PID from disk.
func nativeStop(ctx context.Context, dir string) (stopResult, error) {
	j, err := nativeJob(dir)
	if os.IsNotExist(err) {
		return stopResult{"no-job"}, nil
	}
	if err != nil {
		return stopResult{}, err
	}
	if j.State != "running" {
		return stopResult{"not-running"}, nil
	}
	if isLegacyJob(dir) {
		return stopLegacyJob(ctx, dir)
	}
	if err = os.WriteFile(filepath.Join(dir, "stop"), nil, 0600); err != nil {
		return stopResult{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	for {
		select {
		case <-ctx.Done():
			return stopResult{}, ctx.Err()
		case <-time.After(50 * time.Millisecond):
			j, err = nativeJob(dir)
			if err != nil {
				return stopResult{}, err
			}
			if j.State != "running" {
				return stopResult{"stopped"}, nil
			}
		}
	}
}

func nativeStart(root string, a startArgs) (startResult, error) {
	self, err := os.Executable()
	if err != nil {
		return startResult{}, err
	}
	if err = os.MkdirAll(root, 0700); err != nil {
		return startResult{}, err
	}
	release, err := fsx.Lock(filepath.Join(root, "starting"), 5*time.Second)
	if err != nil {
		return startResult{}, err
	}
	defer release()
	dir := filepath.Join(root, a.ID)
	if err = os.Mkdir(dir, 0700); os.IsExist(err) {
		return startResult{ID: a.ID, Existing: true}, nil
	} else if err != nil {
		return startResult{}, err
	}
	started := false
	defer func() {
		if !started {
			os.RemoveAll(dir)
		}
	}()
	log, err := os.OpenFile(filepath.Join(dir, "out.log"), os.O_CREATE|os.O_WRONLY, 0600)
	if err != nil {
		return startResult{}, err
	}
	defer log.Close()
	meta, err := json.Marshal(Job{ID: a.ID, Exe: exeName(a.Command), Cwd: a.Cwd, Commit: a.Commit, Started: time.Now().UTC().Format(time.RFC3339Nano)})
	if err != nil {
		return startResult{}, err
	}
	if err = os.WriteFile(filepath.Join(dir, "meta.json"), meta, 0600); err != nil {
		return startResult{}, err
	}
	reader, writer, err := os.Pipe()
	if err != nil {
		return startResult{}, err
	}
	defer reader.Close()
	defer writer.Close()
	worker := exec.Command(self, "__job_worker")
	worker.Dir = dir
	worker.Stdout = writer
	worker.Stderr = log
	detachWorker(worker)
	if !filepath.IsAbs(a.Cwd) {
		a.Cwd, err = filepath.Abs(a.Cwd)
		if err != nil {
			return startResult{}, err
		}
	}
	input, err := worker.StdinPipe()
	if err != nil {
		return startResult{}, err
	}
	if err = worker.Start(); err != nil {
		return startResult{}, err
	}
	writer.Close()
	defer worker.Process.Release()
	err = json.NewEncoder(input).Encode(a)
	input.Close()
	if err != nil {
		return startResult{}, err
	}
	var ready [1]byte
	if _, err = io.ReadFull(reader, ready[:]); err != nil {
		details, _ := os.ReadFile(filepath.Join(dir, "out.log"))
		return startResult{}, fmt.Errorf("job worker failed to start: %w %s", err, details)
	}
	started = true
	return startResult{ID: a.ID}, nil
}

// JobWorker runs in a detached session with its working directory set to the private job directory.
func JobWorker() int {
	var a startArgs
	if json.NewDecoder(os.Stdin).Decode(&a) != nil || checkID(a.ID) != nil {
		return 1
	}
	release, err := fsx.Lock("running", time.Second)
	if err != nil {
		return 1
	}
	defer release()
	cmd := jobCommand(a)
	cmd.Dir = a.Cwd
	cmd.Stdout = os.Stderr
	cmd.Stderr = os.Stderr
	wait, err := startGroup(cmd)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	os.Stdout.Write([]byte{1})
	os.Stdout.Close()
	done := make(chan error, 1)
	go func() { done <- wait() }()
	stopped := false
	tick := time.NewTicker(150 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case err := <-done:
			code := 0
			if err != nil {
				code = cmd.ProcessState.ExitCode()
			}
			if code < 0 || stopped { // a signal ended it, as job stop does here: the same code as on Windows
				code = 137
			}
			if os.WriteFile("exit", []byte(strconv.Itoa(code)), 0600) != nil {
				return 1
			}
			return 0
		case <-tick.C:
			if _, err := os.Stat("stop"); err == nil {
				if stopGroup(cmd) {
					// The Windows worker exits to close its Job Object.
					if os.WriteFile("exit", []byte("137"), 0600) != nil {
						return 1
					}
					return 0
				}
				stopped = true
				tick.Stop()
			}
		}
	}
}
