package hub

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/proto"
)

// The edge's operation reaches the hub in its Hello: when the edge asks (it runs with -v), the hub says what it did with each
// frame under that operation, errors included; otherwise it says nothing, so a normal session writes no stderr.
func TestVerboseEdgeGetsOneLinePerFrameUnderItsOp(t *testing.T) {
	h := handlerFunc(func(_ context.Context, f proto.Frame, w io.Writer) error {
		if string(f.Payload) == "bad" {
			return errors.New("rejected")
		}
		return proto.WriteFrame(w, proto.Frame{Kind: proto.KindOK})
	})
	for _, verbose := range []bool{true, false} {
		var log bytes.Buffer
		c, done := pair(t, Config{Handler: h, Log: &log})
		if _, err := proto.ClientHello(c, proto.Hello{Agent: "gitsi-edge", Op: "1a2b3c4d", Verbose: verbose}); err != nil {
			t.Fatal(err)
		}
		for _, p := range []string{"good", "bad"} {
			go proto.WriteFrame(c, proto.Frame{Kind: proto.KindList, Payload: []byte(p)})
			proto.Expect(c, proto.KindOK)
		}
		c.Close()
		if err := wait(t, done); err != nil {
			t.Fatal(err)
		}
		got := log.String()
		if !verbose {
			if got != "" {
				t.Fatalf("without -v the hub must write nothing: %q", got)
			}
			continue
		}
		lines := strings.Split(strings.TrimSpace(got), "\n")
		if len(lines) != 3 || !strings.Contains(lines[0], "session from gitsi-edge") {
			t.Fatalf("%q", got)
		}
		for _, l := range lines {
			if !strings.HasPrefix(l, "[hub] op 1a2b3c4d: ") {
				t.Fatalf("every line carries the op: %q", l)
			}
		}
		if !strings.Contains(lines[1], " ms") || strings.Contains(lines[1], "error") || !strings.HasSuffix(lines[2], "error: rejected") {
			t.Fatalf("%q", got)
		}
	}
}
