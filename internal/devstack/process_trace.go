package devstack

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// processTrace reports commands started by one devstack up operation.
type processTrace struct {
	mu     sync.Mutex
	active atomic.Int64
	stage  atomic.Value
	path   string
	report func(string)
}

func (trace *processTrace) run(run Runner, ctx context.Context, dir string, env map[string]string, input io.Reader, args ...string) ([]byte, error) {
	name := processName(args)
	component := ""
	if env != nil {
		component = env["GITSI_DEVSTACK_COMPONENT"]
	}
	started := time.Now()
	active := trace.active.Add(1)
	trace.write(fmt.Sprintf("start stage=%q process=%q component=%q active=%d", trace.stage.Load(), name, component, active))
	output, err := run(ctx, dir, env, input, args...)
	active = trace.active.Add(-1)
	result := "ok"
	if err != nil {
		result = "failed"
	}
	trace.write(fmt.Sprintf("finish stage=%q process=%q component=%q result=%s duration=%s active=%d", trace.stage.Load(), name, component, result, time.Since(started).Round(time.Millisecond), active))
	return output, err
}

func processName(args []string) string {
	if len(args) == 0 {
		return "unknown"
	}
	name := filepath.Base(args[0])
	if len(args) > 1 {
		switch strings.ToLower(name) {
		case "docker", "docker.exe":
			if strings.EqualFold(args[1], "compose") {
				return "docker compose"
			}
		case "git", "git.exe":
			return "git " + args[1]
		case "mvn", "mvn.cmd", "mvn.exe":
			return "maven"
		}
	}
	return name
}

// maxTraceLog is the size past which processes.log becomes processes.log.1. A variable for tests.
var maxTraceLog int64 = 1 << 20

func (t *processTrace) write(message string) {
	line := time.Now().Format(time.RFC3339) + " " + message
	t.mu.Lock()
	defer t.mu.Unlock()
	if err := os.MkdirAll(filepath.Dir(t.path), 0o700); err == nil {
		if info, err := os.Stat(t.path); err == nil && info.Size() >= maxTraceLog {
			_ = os.Rename(t.path, t.path+".1") // replaces the previous one
		}
		if file, err := os.OpenFile(t.path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600); err == nil {
			_, _ = fmt.Fprintln(file, line)
			_ = file.Close()
		}
	}
	if t.report != nil {
		t.report("Process " + message)
	}
}

func (t *processTrace) setStage(stage string) {
	t.stage.Store(stage)
}

func (e *Engine) trace(stage string) {
	if e.Work == "" || e.Run == nil {
		return
	}
	trace := &processTrace{path: filepath.Join(e.Work, "processes.log")}
	if e.Verbose {
		trace.report = e.Progress
	}
	trace.stage.Store(stage)
	run := e.Run
	e.Run = func(ctx context.Context, dir string, env map[string]string, input io.Reader, args ...string) ([]byte, error) {
		return trace.run(run, ctx, dir, env, input, args...)
	}
	if e.Stage != nil {
		stage := e.Stage
		e.Stage = func(name string) func(*error) {
			trace.setStage(name)
			return stage(name)
		}
	}
}

// traceCheck and traceApply log the commands that occupy the two long parts of up before and after the remote edge checks.
func (e *Engine) traceCheck() { e.trace("checking") }
func (e *Engine) traceApply() { e.trace("starting") }
