package agentcmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/agentexec"
	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/fault"
	"github.com/ShizukaJiku/gitsi/internal/hub"
	"github.com/ShizukaJiku/gitsi/internal/module"
	"github.com/ShizukaJiku/gitsi/internal/policy"
	"github.com/ShizukaJiku/gitsi/internal/proto"
	"github.com/ShizukaJiku/gitsi/internal/testhome"
	"github.com/ShizukaJiku/gitsi/internal/transport"
)

func TestMain(m *testing.M) {
	if os.Getenv(fakeAgent) != "" {
		runFakeAgent(os.Args[1:])
	}
	testhome.Run(m)
}

// fakeSSH starts the hub's serve loop in this process for each session.
type fakeSSH struct {
	handler hub.Router
	caps    []string

	mu    sync.Mutex
	dials int
	fail  error // what the next dials answer
	conns []net.Conn
}

func (*fakeSSH) RemoteOS() string { return "linux" }
func (*fakeSSH) Run(context.Context, string) (transport.Result, error) {
	return transport.Result{}, errors.New("not used")
}
func (*fakeSSH) Forward(context.Context, []transport.Forward) (transport.Tunnel, error) {
	return nil, errors.New("not used")
}
func (f *fakeSSH) Stream(context.Context, string) (transport.Stream, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.dials++
	if f.fail != nil {
		return nil, f.fail
	}
	a, b := net.Pipe()
	f.conns = append(f.conns, a)
	go func() {
		_ = hub.Serve(context.Background(), proto.NewArmorReader(b), proto.NewArmorWriter(b), hub.Config{Caps: f.caps, Handler: hub.Mux{f.handler}})
		b.Close()
	}()
	return a, nil
}

func (f *fakeSSH) drop(next error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fail = next
	for _, c := range f.conns {
		c.Close()
	}
	f.conns = nil
}

// buffer is an output several goroutines write.
type buffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *buffer) Write(p []byte) (int, error) { b.mu.Lock(); defer b.mu.Unlock(); return b.b.Write(p) }
func (b *buffer) String() string              { b.mu.Lock(); defer b.mu.Unlock(); return b.b.String() }

func hubEnv() (*module.Env, *buffer, *buffer) {
	cfg := config.Default()
	cfg.Role = config.RoleHub
	out, errb := &buffer{}, &buffer{}
	return &module.Env{Config: cfg, Stdin: strings.NewReader(""), Stdout: out, Stderr: errb}, out, errb
}

type opened struct {
	ssh    *fakeSSH
	out    *buffer
	off    *atomic.Bool // the policy
	paired *atomic.Bool // with another hub, by hand
	stdin  io.Writer
	cancel context.CancelFunc
	done   chan error
}

// open runs `agent open` on an edge until the test ends and waits for its session.
func open(t *testing.T, args ...string) *opened {
	t.Helper()
	henv, _, _ := hubEnv()
	h, caps := HubHandler(henv)
	o := &opened{ssh: &fakeSSH{handler: h, caps: caps}, out: &buffer{}, off: &atomic.Bool{}, paired: &atomic.Bool{}, done: make(chan error, 1)}

	oldLoad, oldTerm, oldFirst, oldCheck := liveConfig, isTerminal, retryFirst, checkEvery
	liveConfig = func() (*config.Config, error) {
		cfg := config.Default()
		cfg.Policy.AllowAgentExec = !o.off.Load()
		if o.paired.Load() {
			cfg.Hub.Host, cfg.Hub.Pairing = "desk", "other"
		}
		return cfg, nil
	}
	isTerminal = func(io.Reader) bool { return true }
	retryFirst, checkEvery = 10*time.Millisecond, 20*time.Millisecond

	in, w := io.Pipe()
	o.stdin = w
	ctx, cancel := context.WithCancel(context.Background())
	o.cancel = cancel
	env := &module.Env{Config: config.Default(), Transport: o.ssh, Stdin: in, Stdout: o.out, Stderr: o.out}
	finished := make(chan struct{})
	go func() { defer close(finished); o.done <- openCmd(ctx, env, args) }()
	t.Cleanup(func() {
		cancel()
		w.Close()
		<-finished
		waitFor(t, "the hub withdraws the session", func() bool { return len(sessions()) == 0 }) // the next test must not see it
		liveConfig, isTerminal, retryFirst, checkEvery = oldLoad, oldTerm, oldFirst, oldCheck
	})
	o.waitSession(t)
	return o
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(15 * time.Second); !ok(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting: " + what)
		}
	}
}

func sessions() []agentexec.Session {
	dir, _ := agentexec.DefaultDir()
	list, _ := agentexec.List(dir)
	return list
}

func (o *opened) waitSession(t *testing.T) {
	t.Helper()
	waitFor(t, "a session", func() bool {
		select {
		case err := <-o.done:
			t.Fatalf("agent open ended: %v\n%s", err, o.out)
		default:
		}
		return len(sessions()) == 1
	})
}

func (o *opened) end(t *testing.T) error {
	t.Helper()
	select {
	case err := <-o.done:
		return err
	case <-time.After(15 * time.Second):
		t.Fatalf("agent open did not end:\n%s", o.out)
		return nil
	}
}

func agentRun(t *testing.T, env *module.Env, args ...string) error {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	return runCmd(ctx, env, args)
}

func TestOpenRunAndList(t *testing.T) {
	o := open(t)
	env, out, errb := hubEnv()
	err := agentRun(t, env, "-shell", "sh", "echo out; echo err >&2; exit 7")
	var exit *module.ExitError
	if !errors.As(err, &exit) || exit.Code != 7 || out.String() != "out\n" || errb.String() != "err\n" {
		t.Fatalf("%v %q %q", err, out, errb)
	}
	if err := agentRun(t, env, "--", "sh", "-c", "echo $0", "-x"); err != nil || !strings.HasSuffix(out.String(), "-x\n") {
		t.Fatalf("the command's own options must reach it: %v %q", err, out)
	}
	for _, want := range []string{"Agent session open", "#1 > [sh] echo out", "#1 | out\n", "#1 | err\n", "#1 = exit 7 in "} {
		if !strings.Contains(o.out.String(), want) {
			t.Errorf("the edge's terminal misses %q:\n%s", want, o.out)
		}
	}

	env, out, _ = hubEnv()
	if err := lsCmd(context.Background(), env, nil); err != nil || !strings.Contains(out.String(), sessions()[0].Edge) {
		t.Fatalf("%v %q", err, out)
	}
	env.JSON = true
	env.Stdout = &bytes.Buffer{}
	if err := lsCmd(context.Background(), env, nil); err != nil {
		t.Fatal(err)
	}
	var list []agentexec.Session
	if err := json.Unmarshal(env.Stdout.(*bytes.Buffer).Bytes(), &list); err != nil || len(list) != 1 || list[0].Cwd == "" {
		t.Fatalf("%v %s", err, env.Stdout)
	}

	o.cancel()
	if err := o.end(t); err != nil || !strings.Contains(o.out.String(), "Agent session closed here.") {
		t.Fatalf("%v\n%s", err, o.out)
	}
	home, _ := os.UserHomeDir()
	log, _ := os.ReadFile(filepath.Join(home, ".gitsi", "audit.log"))
	for _, want := range []string{"agent.open\t", "agent.run\t#1 in ", "echo err >&2; exit 7", "agent.end\t#1 exit 7", "agent.close\tclosed here"} {
		if !strings.Contains(string(log), want) {
			t.Errorf("audit.log misses %q:\n%s", want, log)
		}
	}
}

func TestRunJSON(t *testing.T) {
	open(t)
	run := func(args ...string) (result, error) {
		env, out, _ := hubEnv()
		env.JSON = true
		err := agentRun(t, env, args...)
		var r result
		if jerr := json.Unmarshal([]byte(out.String()), &r); jerr != nil {
			t.Fatalf("%v: %q", jerr, out)
		}
		return r, err
	}
	var exit *module.ExitError
	r, err := run("-shell", "sh", "echo 'ñ'; echo e >&2; exit 17")
	if !errors.As(err, &exit) || exit.Code != 17 || r.Exit != 17 || r.Error != "" || r.Stdout != "ñ\n" || r.Stderr != "e\n" || r.Truncated || r.Edge == "" {
		t.Fatalf("%v %+v", err, r)
	}
	// the same code, but this one is gitsi's
	r, err = run("-timeout", "300ms", "-shell", "sh", "sleep 30")
	if !errors.As(err, &exit) || exit.Code != 17 || r.Error != "timeout" || r.Message == "" {
		t.Fatalf("%v %+v", err, r)
	}
	r, err = run("gitsi-no-such-program")
	if !errors.As(err, &exit) || exit.Code != 1 || r.Error != "not-started" {
		t.Fatalf("%v %+v", err, r)
	}
}

func TestRunWithoutASession(t *testing.T) {
	env, out, _ := hubEnv()
	err := agentRun(t, env, "whoami")
	if fe, ok := fault.As(err); !ok || fe.Kind.ExitCode() != 11 || !strings.Contains(fe.Hint, "gitsi agent open") {
		t.Fatalf("%v", err)
	}
	if err := lsCmd(context.Background(), env, nil); err != nil || !strings.Contains(out.String(), "gitsi agent open") {
		t.Fatalf("%v %q", err, out)
	}
	env.JSON, env.Stdout = true, &bytes.Buffer{}
	if err := lsCmd(context.Background(), env, nil); err != nil || strings.TrimSpace(env.Stdout.(*bytes.Buffer).String()) != "[]" {
		t.Fatalf("%v %s", err, env.Stdout)
	}
}

func TestRunRejectsBadUsage(t *testing.T) {
	env, _, _ := hubEnv()
	for _, args := range [][]string{{}, {"-shell", "sh"}, {"-shell", "sh", "a", "b"}, {"-shell", "fish", "a"}, {"-timeout", "-1s", "a"}, {"-shell", "sh", "-"}} {
		err := agentRun(t, env, args...)
		if _, isFault := fault.As(err); err == nil || isFault {
			t.Errorf("%q: %v", args, err)
		}
	}
}

func TestRunReadsTheScriptFromTheInput(t *testing.T) {
	open(t)
	env, out, _ := hubEnv()
	env.Stdin = strings.NewReader("for i in 1 2; do\n  echo \"n $i\"\ndone\n")
	if err := agentRun(t, env, "-shell", "sh", "-"); err != nil || out.String() != "n 1\nn 2\n" {
		t.Fatalf("%v %q", err, out)
	}
}

func TestAskApprovesOneOrAll(t *testing.T) {
	o := open(t, "-ask")
	answer := func(text string) { // typed only once the question is on screen: an earlier line does not count
		asked := strings.Count(o.out.String(), " ? Run it in ")
		go func() {
			for strings.Count(o.out.String(), " ? Run it in ") == asked {
				time.Sleep(5 * time.Millisecond)
			}
			_, _ = io.WriteString(o.stdin, text+"\n")
		}()
	}
	run := func() (string, string, error) {
		env, out, errb := hubEnv()
		err := agentRun(t, env, "-shell", "sh", "echo ran")
		return out.String(), errb.String(), err
	}
	_, _ = io.WriteString(o.stdin, "y\n") // typed ahead
	for _, no := range []string{"n", "", "what"} {
		answer(no)
		if out, errb, err := run(); out != "" || err == nil || !strings.Contains(err.Error(), "denied") || !strings.Contains(errb, "waiting for approval") {
			t.Fatalf("%q: %q %q %v", no, out, errb, err)
		}
	}
	answer("y")
	if out, _, err := run(); out != "ran\n" || err != nil {
		t.Fatalf("%q %v", out, err)
	}
	answer("a")
	for range 2 {
		if out, _, err := run(); out != "ran\n" || err != nil {
			t.Fatalf("%q %v", out, err)
		}
	}
}

func TestAskNeedsATerminal(t *testing.T) {
	env := &module.Env{Config: config.Default(), Stdin: strings.NewReader(""), Stdout: io.Discard, Stderr: io.Discard}
	if err := openCmd(context.Background(), env, []string{"-ask"}); err == nil || !strings.Contains(err.Error(), "terminal") {
		t.Fatal(err)
	}
}

func TestOpenClosesWhenIdle(t *testing.T) {
	o := open(t, "-idle", "1500ms")
	env, _, _ := hubEnv()
	if err := agentRun(t, env, "-shell", "sh", "sleep 3"); err != nil { // longer than the limit: running is activity
		t.Fatal(err)
	}
	if err := o.end(t); err != nil || !strings.Contains(o.out.String(), "closed after 1.5s without commands") {
		t.Fatalf("%v\n%s", err, o.out)
	}
	// the session leaves the list as it closes; a slow machine may list it a moment longer
	waitFor(t, "the closed session to leave the list", func() bool { return len(sessions()) == 0 })
}

func TestTurningThePolicyOffClosesTheSession(t *testing.T) {
	o := open(t)
	o.off.Store(true)
	if fe, ok := fault.As(o.end(t)); !ok || fe.Kind != fault.FeatureOff {
		t.Fatalf("%v\n%s", fe, o.out)
	}
}

func TestOpenReconnects(t *testing.T) {
	o := open(t)
	o.ssh.drop(errors.New("network down"))
	waitFor(t, "a failed attempt", func() bool { return strings.Contains(o.out.String(), "Not yet: ") })
	o.ssh.drop(nil)
	waitFor(t, "connected again", func() bool { return strings.Contains(o.out.String(), "Connected again.") })
	o.waitSession(t)
	env, out, _ := hubEnv()
	if err := agentRun(t, env, "-shell", "sh", "echo back"); err != nil || out.String() != "back\n" {
		t.Fatalf("%v %q", err, out)
	}
	o.ssh.drop(fault.New(fault.Auth, "key rejected", ""))
	if fe, ok := fault.As(o.end(t)); !ok || fe.Kind != fault.Auth {
		t.Fatalf("what trying again does not fix must end it: %v", fe)
	}
}

func TestOpenNeedsAHubThatKnowsAgentSessions(t *testing.T) {
	ssh := &fakeSSH{handler: handler{}}
	env := &module.Env{Config: config.Default(), Transport: ssh, Stdin: strings.NewReader(""), Stdout: io.Discard, Stderr: io.Discard}
	fe, ok := fault.As(openCmd(context.Background(), env, nil))
	if !ok || fe.Kind != fault.HubBinary || !strings.Contains(fe.Hint, "gitsi update -publish") {
		t.Fatalf("%+v", fe)
	}
}

func TestHandlerRefusesWhatItDoesNotKnow(t *testing.T) {
	env, _, _ := hubEnv()
	h, _ := HubHandler(env)
	env.Config.Role = config.RoleEdge
	onEdge, caps := HubHandler(env)
	if len(caps) != 0 {
		t.Fatal("an edge announced agent sessions")
	}
	frame := func(v string) proto.Frame { return proto.Frame{Kind: proto.KindAgent, Payload: []byte(v)} }
	for _, c := range []struct {
		h       hub.Router
		payload string
	}{{h, "{"}, {h, `{"mode":"other","edge":"a@b"}`}, {h, `{"mode":"exec","edge":"../a@b"}`}, {onEdge, `{"mode":"exec","edge":"a@b"}`}} {
		if err := c.h.(hub.SessionHandler).HandleSession(context.Background(), frame(c.payload), strings.NewReader(""), io.Discard); err == nil {
			t.Errorf("%s was accepted", c.payload)
		}
	}
}

func TestScreenPrintsWholeLinesWithoutControlSequences(t *testing.T) {
	var out bytes.Buffer
	s := &screen{out: &out}
	s.show(1, agentexec.Event{Type: agentexec.EventOut, Data: "one\ntw"})
	s.show(2, agentexec.Event{Type: agentexec.EventOut, Data: "\x1b[2Jother\n"})
	s.show(1, agentexec.Event{Type: agentexec.EventOut, Data: "o\nrest"})
	s.show(1, agentexec.Event{Type: agentexec.EventDone, Failure: "timeout", Message: "late"})
	if got := out.String(); got != "#1 | one\n#2 | [2Jother\n#1 | two\n#1 | rest\n#1 = timeout: late\n" {
		t.Fatalf("%q", got)
	}
	out.Reset()
	s.quiet = true
	s.show(3, agentexec.Event{Type: agentexec.EventOut, Data: "x\n"})
	s.show(3, agentexec.Event{Type: agentexec.EventDone, DurationMS: 1500})
	if got := out.String(); got != "#3 = exit 0 in 1.5s\n" {
		t.Fatalf("%q", got)
	}
}

func TestCappedKeepsTheBeginning(t *testing.T) {
	var c capped
	_, _ = c.WriteString(strings.Repeat("x", maxCaptured-1))
	_, _ = c.WriteString("ñandú")
	_, _ = c.WriteString("more")
	if !c.cut || c.Len() != maxCaptured-1 {
		t.Fatalf("%v %d", c.cut, c.Len())
	}
}

func TestShortDuration(t *testing.T) {
	for d, want := range map[time.Duration]string{time.Hour: "1h", 90 * time.Minute: "1h30m", 10 * time.Minute: "10m", 45 * time.Second: "45s", 0: "0s"} {
		if got := shortDuration(d); got != want {
			t.Errorf("%v: %q", d, got)
		}
	}
}

func TestFeatureOfEachCommand(t *testing.T) {
	for _, c := range New().Commands() {
		if onEdge := c.Roles == module.Edge; onEdge != (c.Feature != "") || onEdge != c.NeedsHub {
			t.Errorf("%s: roles %v, feature %q, needs hub %v", c.Name, c.Roles, c.Feature, c.NeedsHub)
		}
	}
	if err := policy.Check(config.Default().Policy, policy.AgentExec); err == nil {
		t.Fatal("agent sessions must come disabled")
	}
}
