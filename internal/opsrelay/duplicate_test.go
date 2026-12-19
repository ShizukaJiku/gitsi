package opsrelay

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/hubop"
	"github.com/ShizukaJiku/gitsi/internal/proto"
)

// A stream number in use again would orphan the running operation's cancel: the session ends.
func TestRepeatedStreamEndsTheSession(t *testing.T) {
	request, err := json.Marshal(hubop.Request{V: hubop.Version, Op: "wait"})
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(opFrame{S: 7, Body: request})
	if err != nil {
		t.Fatal(err)
	}
	frame := proto.Frame{Kind: proto.KindOp, Payload: body}
	var in bytes.Buffer
	if err := proto.WriteFrame(&in, frame); err != nil {
		t.Fatal(err)
	}
	lookup := func(string) (hubop.Handler, error) {
		return func(ctx context.Context, _ json.RawMessage, _ func(hubop.Event)) (any, error) {
			<-ctx.Done() // still running when the second frame arrives
			return nil, ctx.Err()
		}, nil
	}
	err = Router{Lookup: lookup}.HandleSession(context.Background(), frame, &in, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "already running") {
		t.Fatalf("%v", err)
	}
}
