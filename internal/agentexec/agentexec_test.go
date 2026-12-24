package agentexec

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/fault"
	"github.com/ShizukaJiku/gitsi/internal/gateway"
	"github.com/ShizukaJiku/gitsi/internal/testhome"
)

// The test binary is also the command the tests run on the edge.
func TestMain(m *testing.M) {
	if len(os.Args) > 2 && os.Args[1] == "helper" {
		helper(os.Args[2], os.Args[3:])
		return
	}
	testhome.Run(m)
}

func helper(mode string, args []string) {
	switch mode {
	case "echo": // <stdout> <stderr> <exit>
		fmt.Println(args[0])
		fmt.Fprintln(os.Stderr, args[1])
		code, _ := strconv.Atoi(args[2])
		os.Exit(code)
	case "stdin":
		data, err := io.ReadAll(os.Stdin)
		fmt.Printf("%d %v\n", len(data), err)
	case "pwd":
		wd, _ := os.Getwd()
		fmt.Println(wd)
	case "env":
		for _, name := range args {
			fmt.Printf("%s=%s\n", name, os.Getenv(name))
		}
	case "big":
		n, _ := strconv.Atoi(args[0])
		line := strings.Repeat("x", 99) + "\n"
		for range n / 100 {
			fmt.Print(line)
		}
	case "sleep":
		fmt.Println("started")
		time.Sleep(time.Minute)
	case "beat": // writes to <file> while it lives
		for range 600 {
			f, err := os.OpenFile(args[0], os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
			if err == nil {
				_, _ = f.WriteString(".")
				f.Close()
			}
			time.Sleep(20 * time.Millisecond)
		}
	case "parent": // <file> <stay|leave>: starts a "beat" that shares its output
		self, _ := os.Executable()
		child := exec.Command(self, "helper", "beat", args[0])
		child.Stdout = os.Stdout
		if err := child.Start(); err != nil {
			os.Exit(1)
		}
		for size(args[0]) == 0 {
			time.Sleep(5 * time.Millisecond)
		}
		fmt.Println("started")
		if args[1] == "stay" {
			_ = child.Wait()
		}
	}
}

func size(path string) int64 {
	st, err := os.Stat(path)
	if err != nil {
		return 0
	}
	return st.Size()
}

func self(args ...string) []string {
	exe, _ := os.Executable()
	return append([]string{exe, "helper"}, args...)
}

type rig struct {
	dir    string // the hub's records
	work   string // the edge's folder
	runner *Runner
	end    func() // ends the session as a dropped connection would
	ended  chan struct{}

	mu    sync.Mutex
	audit []string
	shown []Event
}

const testEdge = "ana@laptop"

func newRig(t *testing.T) *rig {
	t.Helper()
	r := &rig{dir: t.TempDir(), work: t.TempDir()}
	r.runner = &Runner{Dir: r.work, Allowed: func() error { return nil },
		Audit: func(action, detail string) {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.audit = append(r.audit, action+" "+detail)
		},
		Show: func(_ int, e Event) { r.mu.Lock(); defer r.mu.Unlock(); r.shown = append(r.shown, e) },
	}
	r.end, r.ended = open(t, r.dir, testEdge, r.runner)
	return r
}

// open joins a runner to a hub session and waits until it is published.
func open(t *testing.T, dir, edge string, runner *Runner) (end func(), ended chan struct{}) {
	t.Helper()
	a, b := net.Pipe()
	var sides sync.WaitGroup
	before := time.Now()
	sides.Go(func() {
		_ = Serve(context.Background(), dir, Session{Edge: edge, OS: "windows", Cwd: "C:\\w"}, gateway.NewLink(a, nil))
	})
	sides.Go(func() { _ = runner.Serve(context.Background(), gateway.NewLink(b, nil)) })
	ended = make(chan struct{})
	go func() { sides.Wait(); close(ended) }()
	end = func() { a.Close(); b.Close() }
	t.Cleanup(func() { end(); <-ended })
	waitFor(t, "the session is published", func() bool {
		list, _ := List(dir)
		for _, s := range list {
			if s.Edge == edge && !s.Since.Before(before) {
				return true
			}
		}
		return false
	})
	return end, ended
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(15 * time.Second); !ok(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting: " + what)
		}
	}
}

type outcome struct {
	out, err string
	waiting  bool
	end      Event
}

func (r *rig) run(t *testing.T, ctx context.Context, req Request) outcome {
	t.Helper()
	var o outcome
	_, end, err := Run(ctx, r.dir, "", req, func(e Event) {
		switch e.Type {
		case EventOut:
			o.out += e.Data
		case EventErr:
			o.err += e.Data
		case EventWaiting:
			o.waiting = true
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	o.end = end
	return o
}

func TestRunReturnsOutputAndExitCode(t *testing.T) {
	r := newRig(t)
	got := r.run(t, context.Background(), Request{Argv: self("echo", "salida ñ", `a "b" \ c`, "7")})
	if got.out != "salida ñ\n" || got.err != `a "b" \ c`+"\n" || got.end.Exit != 7 || got.end.Failure != "" {
		t.Fatalf("%+v", got)
	}
	if got := r.run(t, context.Background(), Request{Argv: self("stdin")}); got.out != "0 <nil>\n" {
		t.Fatalf("the input must be empty: %+v", got)
	}
	sub := filepath.Join(r.work, "con ñ y espacio")
	if err := os.Mkdir(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	if got := r.run(t, context.Background(), Request{Argv: self("pwd"), Cwd: "con ñ y espacio"}); !strings.HasSuffix(got.out, "con ñ y espacio\n") {
		t.Fatalf("%+v", got)
	}
	if got := r.run(t, context.Background(), Request{Shell: "sh", Script: "echo hi | tr h H; exit 3"}); got.out != "Hi\n" || got.end.Exit != 3 {
		t.Fatalf("%+v", got)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	log := strings.Join(r.audit, "\n")
	for _, want := range []string{"agent.run #1 in " + r.work, `"salida ñ"`, "agent.end #1 exit 7 in ", "agent.run #4", "[sh] echo hi | tr h H; exit 3"} {
		if !strings.Contains(log, want) {
			t.Errorf("the audit misses %q:\n%s", want, log)
		}
	}
}

// Nothing an agent runs may wait for an answer nobody on the edge sees: neither git's prompt nor Git Credential Manager's
// window, which ignores GIT_TERMINAL_PROMPT (#55).
func TestRunNeverPromptsForCredentials(t *testing.T) {
	r := newRig(t)
	got := r.run(t, context.Background(), Request{Argv: self("env", "GIT_TERMINAL_PROMPT", "GCM_INTERACTIVE")})
	if got.out != "GIT_TERMINAL_PROMPT=0\nGCM_INTERACTIVE=never\n" {
		t.Fatalf("%+v", got)
	}
}

func TestRunMoreOutputThanTheWindow(t *testing.T) {
	r := newRig(t)
	if got := r.run(t, context.Background(), Request{Argv: self("big", "3000000")}); len(got.out) != 3000000 || got.end.Failure != "" {
		t.Fatalf("%d bytes, %+v", len(got.out), got.end)
	}
}

func TestRunWhatCannotStart(t *testing.T) {
	r := newRig(t)
	for name, req := range map[string]Request{
		"program": {Argv: []string{"gitsi-no-such-program"}},
		"folder":  {Argv: self("pwd"), Cwd: "nowhere"},
		"shell":   {Shell: "zsh", Script: "x"},
		"nothing": {},
	} {
		if got := r.run(t, context.Background(), req); got.end.Failure != FailNotStarted || got.end.Message == "" {
			t.Errorf("%s: %+v", name, got.end)
		}
	}
}

func TestRunTimeoutStopsTheWholeTree(t *testing.T) {
	r := newRig(t)
	beat := filepath.Join(t.TempDir(), "beat")
	got := r.run(t, context.Background(), Request{Argv: self("parent", beat, "stay"), TimeoutMS: 1500})
	if got.end.Failure != FailTimeout || got.end.DurationMS > 8000 || got.out != "started\n" {
		t.Fatalf("%+v", got)
	}
	stopped(t, beat)
}

// stopped checks that what wrote to path no longer lives.
func stopped(t *testing.T, path string) {
	t.Helper()
	before := size(path)
	if before == 0 {
		t.Fatal("the grandchild never ran: the test proves nothing")
	}
	time.Sleep(300 * time.Millisecond)
	if after := size(path); after != before {
		t.Fatal("a process outlived its command")
	}
}

func TestACommandThatEndsLeavesNothingRunning(t *testing.T) {
	old := waitDelay
	waitDelay = 200 * time.Millisecond
	t.Cleanup(func() { waitDelay = old }) // after the session of newRig ended
	r := newRig(t)
	beat := filepath.Join(t.TempDir(), "beat")
	got := r.run(t, context.Background(), Request{Argv: self("parent", beat, "leave")})
	if got.end.Failure != "" || got.end.Exit != 0 || got.out != "started\n" {
		t.Fatalf("%+v", got)
	}
	stopped(t, beat)
}

func TestLeavingStopsTheCommand(t *testing.T) {
	r := newRig(t)
	beat := filepath.Join(t.TempDir(), "beat")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	_, end, err := Run(ctx, r.dir, "", Request{Argv: self("parent", beat, "stay")}, func(Event) { cancel() })
	if err != nil || end.Failure != FailLost {
		t.Fatalf("%+v, %v", end, err)
	}
	waitFor(t, "the edge notices", func() bool { r.runner.mu.Lock(); defer r.runner.mu.Unlock(); return r.runner.running == 0 })
	stopped(t, beat)
}

func TestTheEndOfTheSessionStopsTheCommand(t *testing.T) {
	r := newRig(t)
	beat := filepath.Join(t.TempDir(), "beat")
	_, end, err := Run(context.Background(), r.dir, "", Request{Argv: self("parent", beat, "stay")}, func(Event) { r.end() })
	if err != nil || end.Failure != FailLost {
		t.Fatalf("%+v, %v", end, err)
	}
	<-r.ended // Serve returns only after the command stopped
	stopped(t, beat)
	if _, _, err := Run(context.Background(), r.dir, "", Request{Argv: self("pwd")}, nil); !unreachable(err) {
		t.Fatalf("got %v", err)
	}
}

func unreachable(err error) bool {
	fe, ok := fault.As(err)
	return ok && fe.Kind == fault.Unreachable && strings.Contains(fe.Hint, "gitsi agent open")
}

func TestPolicyTurnedOffMidSession(t *testing.T) {
	r := newRig(t)
	var off atomic.Bool
	r.runner.Allowed = func() error {
		if off.Load() {
			return errors.New("it is off")
		}
		return nil
	}
	if got := r.run(t, context.Background(), Request{Argv: self("pwd")}); got.end.Failure != "" {
		t.Fatalf("%+v", got)
	}
	off.Store(true)
	if got := r.run(t, context.Background(), Request{Argv: self("pwd")}); got.end.Failure != FailDenied || got.end.Message != "it is off" || got.out != "" {
		t.Fatalf("%+v", got)
	}
}

func TestApproval(t *testing.T) {
	r := newRig(t)
	allow := false
	r.runner.Approve = func(_ context.Context, _ int, req Request, cwd string) bool {
		time.Sleep(300 * time.Millisecond) // longer than the command's own limit: the wait does not count
		return allow && strings.Contains(req.String(), "pwd") && cwd == r.work
	}
	beat := filepath.Join(t.TempDir(), "beat")
	if got := r.run(t, context.Background(), Request{Argv: self("beat", beat)}); !got.waiting || got.end.Failure != FailDenied || size(beat) != 0 {
		t.Fatalf("%+v", got)
	}
	allow = true
	if got := r.run(t, context.Background(), Request{Argv: self("pwd"), TimeoutMS: 60_000}); !got.waiting || got.end.Failure != "" {
		t.Fatalf("%+v", got)
	}
	// the session began to close while the question was on the screen
	r.runner.Approve = func(context.Context, int, Request, string) bool { r.runner.Leave(true); return true }
	if got := r.run(t, context.Background(), Request{Argv: self("beat", beat)}); got.end.Failure != FailDenied || size(beat) != 0 {
		t.Fatalf("%+v", got)
	}
}

func TestSeveralCommandsAtOnceUpToTheLimit(t *testing.T) {
	r := newRig(t)
	ctx, cancel := context.WithCancel(context.Background())
	var running sync.WaitGroup
	started := make(chan struct{}, MaxRunning)
	for range MaxRunning {
		running.Go(func() {
			_, _, _ = Run(ctx, r.dir, "", Request{Argv: self("sleep")}, func(Event) { started <- struct{}{} })
		})
	}
	for range MaxRunning {
		<-started
	}
	if r.runner.Idle() > 10*time.Millisecond {
		t.Error("a running command is activity")
	}
	if got := r.run(t, context.Background(), Request{Argv: self("pwd")}); got.end.Failure != FailBusy {
		t.Errorf("%+v", got)
	}
	cancel()
	running.Wait()
	waitFor(t, "a slot is free", func() bool {
		return r.run(t, context.Background(), Request{Argv: self("pwd")}).end.Failure == ""
	})
}

func TestRunChoosesTheEdge(t *testing.T) {
	r := newRig(t)
	other := &Runner{Dir: t.TempDir(), Allowed: r.runner.Allowed}
	open(t, r.dir, "eva@desk", other)
	var several *SeveralError
	if _, _, err := Run(context.Background(), r.dir, "", Request{Argv: self("pwd")}, nil); !errors.As(err, &several) || len(several.Edges) != 2 {
		t.Fatalf("got %v", err)
	}
	var out string
	edge, end, err := Run(context.Background(), r.dir, "Eva@desk", Request{Argv: self("pwd")}, func(e Event) { out += e.Data })
	if err != nil || edge != "eva@desk" || end.Failure != "" || !strings.Contains(out, filepath.Base(other.Dir)) {
		t.Fatalf("%s %q %+v %v", edge, out, end, err)
	}
	if _, _, err := Run(context.Background(), r.dir, "leo@desk", Request{Argv: self("pwd")}, nil); !unreachable(err) || !strings.Contains(err.Error(), "leo@desk") {
		t.Fatalf("got %v", err)
	}
}

// A reconnection publishes its session before the old one is known to be dead.
func TestANewSessionOfTheSameEdgeReplacesTheOld(t *testing.T) {
	r := newRig(t)
	open(t, r.dir, testEdge, &Runner{Dir: t.TempDir(), Allowed: r.runner.Allowed})
	r.end()
	<-r.ended
	if list, err := List(r.dir); err != nil || len(list) != 1 {
		t.Fatalf("the old session removed the new one's record: %v %v", list, err)
	}
	if got := r.run(t, context.Background(), Request{Argv: self("pwd")}); got.end.Failure != "" {
		t.Fatalf("%+v", got)
	}
}

func TestAWrongKeyRunsNothing(t *testing.T) {
	r := newRig(t)
	path := filepath.Join(r.dir, testEdge+".json")
	var rec record
	data, err := os.ReadFile(path)
	if err != nil || json.Unmarshal(data, &rec) != nil {
		t.Fatal(err)
	}
	rec.Key = "guessed"
	data, _ = json.Marshal(rec)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Run(context.Background(), r.dir, "", Request{Argv: self("pwd")}, nil); !unreachable(err) {
		t.Fatalf("got %v", err)
	}
	if r.mu.Lock(); len(r.audit) > 0 {
		t.Fatalf("something ran: %v", r.audit)
	}
	r.mu.Unlock()
}

func TestListForgetsDeadSessions(t *testing.T) {
	dir := t.TempDir()
	if list, err := List(filepath.Join(dir, "none")); err != nil || len(list) != 0 {
		t.Fatal(list, err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	if _, err := publish(dir, record{Session: Session{Edge: testEdge}, Port: port}); err != nil {
		t.Fatal(err)
	}
	if list, err := List(dir); err != nil || len(list) != 0 {
		t.Fatal(list, err)
	}
	if left, _ := os.ReadDir(dir); len(left) != 0 {
		t.Fatal("the dead record is still there")
	}
}

func TestServeRefusesAnEdgeNameThatIsNotOne(t *testing.T) {
	for _, name := range []string{"", "ana", "../x@y", "a@b/c", "a@b@c", strings.Repeat("x", 65) + "@y"} {
		if err := Serve(context.Background(), t.TempDir(), Session{Edge: name}, nil); err == nil {
			t.Errorf("%q was accepted", name)
		}
	}
}

func TestRequestStringHidesNothing(t *testing.T) {
	got := Request{Argv: []string{"git", "log", "", "a b", "x\x1b[2Jy\u202ez", "l1\rl2"}}.String()
	if got != "git log \"\" \"a b\" x\uFFFD[2Jy\uFFFDz l1\uFFFDl2" {
		t.Fatalf("%q", got)
	}
	if got := Printable("50%\rdone\x1b[0m\u202e\n"); got != "50%\ndone[0m\n" {
		t.Fatalf("%q", got)
	}
	if got := (Request{Shell: "bash", Script: "a\nb"}).String(); got != "[bash] a\nb" {
		t.Fatalf("%q", got)
	}
}
