package opsrelay

import (
	"context"
	"fmt"
	"io"
	"strings"
	"testing"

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
