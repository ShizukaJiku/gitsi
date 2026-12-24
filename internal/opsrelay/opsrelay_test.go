package opsrelay

import (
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

	"github.com/ShizukaJiku/gitsi/internal/hub"
	"github.com/ShizukaJiku/gitsi/internal/hubop"
	"github.com/ShizukaJiku/gitsi/internal/proto"
)

// rig is a hub's serve loop and an edge's relay joined by pipes, and a CLI's Via over the relay's endpoint.
type rig struct {
	t       *testing.T
	dir     string
	ctx     context.Context
	cancel  context.CancelFunc
	inner   *innerCaller
	via     *Via
	release chan struct{}
	started atomic.Int32
	cut     func() // ends the session as a dropped connection would
	opCtxs  chan context.Context
}

type innerCaller struct {
	calls atomic.Int32
	os    string
	last  atomic.Value // the last command line it was asked to run
	size  atomic.Int64 // the bytes of its last request
}

func (c *innerCaller) RemoteOS() string { return c.os }

func (c *innerCaller) Call(_ context.Context, command string, stdin io.Reader, stdout, _ io.Writer) (int, error) {
	c.calls.Add(1)
	c.last.Store(command)
	n, _ := io.Copy(io.Discard, stdin)
	c.size.Store(n)
	b, _ := hubop.Marshal(hubop.Response{V: hubop.Version, OK: true, Result: json.RawMessage(`"by ssh"`)})
	_, err := stdout.Write(append(b, '\n'))
	return 0, err
}

func newRig(t *testing.T, dialOK bool) *rig {
	t.Helper()
	r := &rig{t: t, dir: t.TempDir(), inner: &innerCaller{}, release: make(chan struct{}), opCtxs: make(chan context.Context, 32)}
	r.ctx, r.cancel = context.WithCancel(context.Background())
	t.Cleanup(r.cancel)
	lookup := func(name string) (hubop.Handler, error) {
		switch name {
		case "echo":
			return func(_ context.Context, args json.RawMessage, emit func(hubop.Event)) (any, error) {
				emit(hubop.Event{Type: "progress", Message: "working"})
				return json.RawMessage(args), nil
			}, nil
		case "big":
			return func(context.Context, json.RawMessage, func(hubop.Event)) (any, error) {
				return strings.Repeat("x", maxAnswer+1), nil
			}, nil
		case "block":
			return func(ctx context.Context, _ json.RawMessage, _ func(hubop.Event)) (any, error) {
				r.started.Add(1)
				r.opCtxs <- ctx
				select {
				case <-r.release:
					return "released", nil
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			}, nil
		}
		return nil, &hubop.Error{Code: hubop.CodeUnknownOp, Message: "no such operation"}
	}
	toHubR, toHubW := io.Pipe()
	toEdgeR, toEdgeW := io.Pipe()
	go func() {
		_ = hub.Serve(r.ctx, toHubR, toEdgeW, hub.Config{Agent: "test", Caps: []string{Cap}, Handler: hub.Mux{Router{Lookup: lookup}}})
	}()
	r.cut = func() {
		// Cut the hub's reply path before EOF cancels its active operation.
		toEdgeW.Close()
		toEdgeR.Close()
		toHubW.Close()
	}
	relay := &Relay{Dir: r.dir, Hub: "u@h:22", Dial: func(ctx context.Context) (io.ReadWriter, func(), error) {
		if !dialOK {
			return nil, nil, errors.New("no hub")
		}
		rw := proto.ReadWriter{Reader: toEdgeR, Writer: toHubW}
		if _, err := proto.ClientHello(rw, proto.Hello{Agent: "edge", Caps: []string{Cap}}); err != nil {
			return nil, nil, err
		}
		return rw, func() {}, nil
	}}
	go func() { _ = relay.Run(r.ctx) }()
	r.via = &Via{Inner: r.inner, Dir: r.dir, Hub: "u@h:22"}
	waitFor(t, func() bool { _, err := os.Stat(filepath.Join(r.dir, endpointName)); return err == nil })
	if dialOK {
		waitFor(t, func() bool { return relay.current() != nil })
	}
	return r
}

func waitFor(t *testing.T, ok func() bool) {
	t.Helper()
	for i := 0; i < 400; i++ {
		if ok() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("timed out waiting")
}

func (r *rig) call(ctx context.Context, op string, args any, result any, onEvent func(hubop.Event)) error {
	return hubop.Call(ctx, r.via, "/opt/gitsi", op, args, result, onEvent, nil)
}

func TestRelayCarriesAnOperationWithItsEvents(t *testing.T) {
	r := newRig(t, true)
	var got map[string]int
	var events []string
	if err := r.call(r.ctx, "echo", map[string]int{"n": 7}, &got, func(e hubop.Event) { events = append(events, e.Message) }); err != nil {
		t.Fatal(err)
	}
	if got["n"] != 7 || len(events) != 1 || events[0] != "working" {
		t.Fatalf("got %v, events %v", got, events)
	}
	if !r.via.Relayed() || r.inner.calls.Load() != 0 {
		t.Fatalf("relayed=%v, ssh calls=%d: it must not start an ssh", r.via.Relayed(), r.inner.calls.Load())
	}
}

func TestAnAnsweredFailureIsNotRetriedThroughSSH(t *testing.T) {
	r := newRig(t, true)
	err := r.call(r.ctx, "nope", nil, nil, nil)
	if err == nil || hubop.Unanswered(err) || r.inner.calls.Load() != 0 {
		t.Fatalf("err=%v ssh calls=%d", err, r.inner.calls.Load())
	}
}

func TestWithoutARelayItGoesThroughSSH(t *testing.T) {
	var s string
	r := &rig{inner: &innerCaller{}}
	r.via = &Via{Inner: r.inner, Dir: t.TempDir(), Hub: "u@h:22"}
	if err := hubop.Call(context.Background(), r.via, "/opt/gitsi", "echo", nil, &s, nil, nil); err != nil || s != "by ssh" || r.via.Relayed() {
		t.Fatalf("err=%v s=%q relayed=%v", err, s, r.via.Relayed())
	}
}

func TestAnotherHubsRelayIsNotUsed(t *testing.T) {
	r := newRig(t, true)
	r.via.Hub = "someone@else:22"
	var s string
	if err := r.call(r.ctx, "echo", "x", &s, nil); err != nil || s != "by ssh" || r.inner.calls.Load() != 1 {
		t.Fatalf("err=%v s=%q ssh=%d", err, s, r.inner.calls.Load())
	}
}

func TestWithoutASessionItGoesThroughSSH(t *testing.T) {
	r := newRig(t, false)
	var s string
	if err := r.call(r.ctx, "echo", "x", &s, nil); err != nil || s != "by ssh" || r.inner.calls.Load() != 1 {
		t.Fatalf("err=%v s=%q ssh=%d", err, s, r.inner.calls.Load())
	}
}

// Operations run at once, up to the limit; the one over it goes through ssh instead of waiting.
func TestTheOperationOverTheLimitGoesThroughSSH(t *testing.T) {
	r := newRig(t, true)
	var wg sync.WaitGroup
	for range maxConcurrent {
		wg.Add(1)
		go func() { defer wg.Done(); var s string; _ = r.call(r.ctx, "block", nil, &s, nil) }()
	}
	waitFor(t, func() bool { return r.started.Load() == maxConcurrent })
	var s string
	if err := r.call(r.ctx, "echo", "x", &s, nil); err != nil || s != "by ssh" || r.inner.calls.Load() != 1 {
		t.Fatalf("err=%v s=%q ssh=%d", err, s, r.inner.calls.Load())
	}
	close(r.release)
	wg.Wait()
}

// A command interrupted on the edge stops the operation on the hub.
func TestInterruptingTheCommandCancelsTheOperation(t *testing.T) {
	r := newRig(t, true)
	ctx, stop := context.WithCancel(r.ctx)
	done := make(chan error, 1)
	go func() { done <- r.call(ctx, "block", nil, nil, nil) }()
	waitFor(t, func() bool { return r.started.Load() == 1 })
	opCtx := <-r.opCtxs
	stop()
	select {
	case <-opCtx.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("the hub's operation was not cancelled")
	}
	if err := <-done; err == nil {
		t.Fatal("an interrupted call must fail")
	}
}

// A session that ends after the request went out is an unanswered call: it is not sent again by ssh (it may have run).
func TestALostSessionIsUnansweredAndNotRepeated(t *testing.T) {
	r := newRig(t, true)
	done := make(chan error, 1)
	go func() { done <- r.call(r.ctx, "block", nil, nil, nil) }()
	waitFor(t, func() bool { return r.started.Load() == 1 })
	r.cut()
	select {
	case err := <-done:
		if !hubop.Unanswered(err) || r.inner.calls.Load() != 0 {
			t.Fatalf("err=%v ssh=%d", err, r.inner.calls.Load())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no answer after the session ended")
	}
}

// A stale endpoint whose port another process now owns gets no request and does not answer in the hub's name.
func TestAStaleEndpointNeverReceivesTheRequest(t *testing.T) {
	dir := t.TempDir()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	received := make(chan string, 4)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				_ = c.SetDeadline(time.Now().Add(2 * time.Second))
				b, _ := io.ReadAll(c)
				received <- string(b)
			}()
		}
	}()
	data, _ := json.Marshal(endpoint{Hub: "u@h:22", Port: ln.Addr().(*net.TCPAddr).Port, Key: "k"})
	if err := os.WriteFile(filepath.Join(dir, endpointName), data, 0o600); err != nil {
		t.Fatal(err)
	}
	inner := &innerCaller{}
	via := &Via{Inner: inner, Dir: dir, Hub: "u@h:22"}
	var s string
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	go func() { time.Sleep(300 * time.Millisecond); ln.Close() }()
	if err := hubop.Call(ctx, via, "/opt/gitsi", "echo", "secret-argument", &s, nil, nil); err != nil && s != "by ssh" {
		t.Logf("fallback result: %v", err)
	}
	for {
		select {
		case got := <-received:
			if got != "" && strings.Contains(got, "secret-argument") {
				t.Fatalf("the request reached a process that does not know the key: %q", got)
			}
		default:
			return
		}
	}
}

// An answer larger than a frame carries goes through ssh, which has no such limit: asking again through the relay would fail again.
func TestAnAnswerTooLargeForTheRelayGoesThroughSSH(t *testing.T) {
	r := newRig(t, true)
	var s string
	if err := r.call(r.ctx, "big", nil, &s, nil); err != nil || s != "by ssh" || r.inner.calls.Load() != 1 {
		t.Fatalf("err=%v s=%q ssh=%d", err, s, r.inner.calls.Load())
	}
}

// The fallback builds its command for the hub's system, not for Windows: Via must tell it, as the transport underneath would.
func TestTheFallbackCommandIsForTheHubsSystem(t *testing.T) {
	r := &rig{inner: &innerCaller{os: "linux"}}
	r.via = &Via{Inner: r.inner, Dir: t.TempDir(), Hub: "u@h:22"}
	if err := hubop.Call(context.Background(), r.via, "/home/u/.gitsi/gitsi", "echo", nil, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	if cmd, _ := r.inner.last.Load().(string); strings.HasPrefix(cmd, "&") || !strings.Contains(cmd, "/home/u/.gitsi/gitsi") {
		t.Fatalf("a Linux hub got %q", cmd)
	}
}

// A session that looks alive but never answers must not hang the command: it ends as an unanswered call and the hub's operation
// is cancelled.
func TestASilentSessionEndsAsUnanswered(t *testing.T) {
	old := opTimeout
	opTimeout = 300 * time.Millisecond
	t.Cleanup(func() { opTimeout = old })
	r := newRig(t, true)
	done := make(chan error, 1)
	go func() { done <- r.call(r.ctx, "block", nil, nil, nil) }()
	waitFor(t, func() bool { return r.started.Load() == 1 })
	opCtx := <-r.opCtxs
	select {
	case err := <-done:
		if !hubop.Unanswered(err) || r.inner.calls.Load() != 0 {
			t.Fatalf("err=%v ssh=%d", err, r.inner.calls.Load())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the command hung")
	}
	select {
	case <-opCtx.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("the hub's operation was not cancelled")
	}
}

// After an operation without an answer, the next command does not wait for the same connection unless the hub said something in it.
func TestASessionThatSaysNothingIsNotUsedAgain(t *testing.T) {
	r, w := io.Pipe()
	defer w.Close()
	s := newSession(proto.ReadWriter{Reader: r, Writer: io.Discard})
	asked := time.Now()
	if err := proto.WriteJSON(w, proto.KindOpOut, outFrame{S: 99}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { s.mu.Lock(); defer s.mu.Unlock(); return !s.heard.IsZero() })
	s.doubt(asked)
	id, call, err := s.start(nil)
	if err != nil {
		t.Fatalf("a hub that speaks keeps its session: %v", err)
	}
	s.doubt(time.Now().Add(time.Second))
	if _, _, err := s.start(nil); err == nil {
		t.Fatal("the next command would wait for a dead connection")
	}
	s.finish(id, call)
	select {
	case <-s.dead:
	case <-time.After(5 * time.Second):
		t.Fatal("the relay does not connect again")
	}
}

// The relay refuses a request over the limit without a word: it goes whole through ssh, and the hub says why it is too large.
func TestARequestOverTheLimitGoesThroughSSH(t *testing.T) {
	r := newRig(t, true)
	size := int64(hubop.MaxRequest + 1)
	if _, err := r.via.Call(r.ctx, "gitsi __hub", strings.NewReader(strings.Repeat("x", int(size))), io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
	if r.via.Relayed() || r.inner.calls.Load() != 1 || r.inner.size.Load() != size {
		t.Fatalf("relayed=%v, ssh calls=%d with %d bytes, want one with %d", r.via.Relayed(), r.inner.calls.Load(), r.inner.size.Load(), size)
	}
}
