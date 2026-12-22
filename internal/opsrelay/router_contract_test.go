package opsrelay

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/hubop"
	"github.com/ShizukaJiku/gitsi/internal/proto"
)

func TestRouterFrameContractAndRelayLogging(t *testing.T) {
	r := Router{}
	for _, kind := range []proto.Kind{proto.KindOp, proto.KindOpCancel} {
		if !r.Handles(kind) {
			t.Errorf("Handles(%d) = false", kind)
		}
	}
	if !r.TakesOver(proto.KindOp) || r.TakesOver(proto.KindOpCancel) {
		t.Fatal("only operation frames begin a session")
	}
	if err := r.Handle(context.Background(), proto.Frame{Kind: proto.KindOp}, io.Discard); err == nil || !strings.Contains(err.Error(), "outside an operations session") {
		t.Fatalf("standalone operation frame = %v", err)
	}
	var logs []string
	relay := &Relay{Logf: func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }}
	relay.logf("dial: %s", "failed")
	(&Relay{}).logf("silent")
	if len(logs) != 1 || logs[0] != "dial: failed" {
		t.Fatalf("relay logs = %v", logs)
	}
}

func TestRouterSessionRejectsInvalidAndUnexpectedFrames(t *testing.T) {
	r := Router{}
	for _, tc := range []struct {
		name string
		f    proto.Frame
		want string
	}{
		{"invalid operation JSON", proto.Frame{Kind: proto.KindOp, Payload: []byte("{")}, "invalid operation frame"},
		{"unexpected frame kind", proto.Frame{Kind: proto.KindHello}, "unexpected frame"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := r.HandleSession(context.Background(), tc.f, strings.NewReader(""), io.Discard)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("HandleSession = %v, want %q", err, tc.want)
			}
		})
	}
}

// Once the hub's gitsi or configuration changed, a session answers no new operation with the old ones: what runs ends, and then
// the session does, so that watch opens another on the new gitsi. The operations already on their way meanwhile are answered too.
func TestAStaleRouterRefusesOperationsAndEndsItsSession(t *testing.T) {
	old := retireGrace
	retireGrace = 300 * time.Millisecond
	defer func() { retireGrace = old }()
	var stale atomic.Bool
	started, release := make(chan struct{}, 4), make(chan struct{})
	r := Router{Stale: stale.Load, Lookup: func(string) (hubop.Handler, error) {
		return func(context.Context, json.RawMessage, func(hubop.Event)) (any, error) {
			started <- struct{}{}
			<-release
			return "done", nil
		}, nil
	}}
	body, err := hubop.Marshal(hubop.Request{V: hubop.Version, Op: "block"})
	if err != nil {
		t.Fatal(err)
	}
	op := func(s uint32) proto.Frame {
		b, _ := json.Marshal(opFrame{S: s, Body: body})
		return proto.Frame{Kind: proto.KindOp, Payload: b}
	}
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	defer inW.Close()
	ended := make(chan error, 1)
	go func() { ended <- r.HandleSession(t.Context(), op(1), inR, outW); outW.Close() }()
	answer := func() (o outFrame) {
		t.Helper()
		f, err := proto.ReadFrame(outR)
		if err != nil || json.Unmarshal(f.Payload, &o) != nil {
			t.Fatalf("answer: %+v, %v", f, err)
		}
		return o
	}
	<-started
	stale.Store(true)
	for s := uint32(2); s <= 3; s++ { // the session goes on reading while operation 1 runs
		if err := proto.WriteFrame(inW, op(s)); err != nil {
			t.Fatal(err)
		}
		if o := answer(); o.S != s || !o.Busy || !o.Retire {
			t.Fatalf("a stale session ran operation %d: %+v", s, o)
		}
	}
	select {
	case err := <-ended:
		t.Fatalf("the session ended with an operation running: %v", err)
	default:
	}
	close(release)
	if o := answer(); o.S != 1 || !o.Done || o.Busy {
		t.Fatalf("the running operation lost its answer: %+v", o)
	}
	time.Sleep(50 * time.Millisecond) // nothing runs now, and the edge sent this one before it knew
	if err := proto.WriteFrame(inW, op(4)); err != nil {
		t.Fatal(err)
	}
	if o := answer(); o.S != 4 || !o.Busy {
		t.Fatalf("an operation sent as the session ends got %+v", o)
	}
	select {
	case err := <-ended:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the stale session goes on")
	}
}
