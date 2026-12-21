package mailbox

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/proto"
)

type scriptedGetChannel struct {
	input  *bytes.Reader
	output bytes.Buffer
}

func (c *scriptedGetChannel) Read(p []byte) (int, error)  { return c.input.Read(p) }
func (c *scriptedGetChannel) Write(p []byte) (int, error) { return c.output.Write(p) }

type failedGetWrite struct{}

func (failedGetWrite) Read([]byte) (int, error)  { return 0, errors.New("unexpected read") }
func (failedGetWrite) Write([]byte) (int, error) { return 0, errors.New("channel closed") }

type rejectedGetWrite struct{}

func (rejectedGetWrite) Write([]byte) (int, error) { return 0, errors.New("destination closed") }

func getResponse(t *testing.T, header []byte, frames ...proto.Frame) *scriptedGetChannel {
	t.Helper()
	var in bytes.Buffer
	if err := proto.WriteFrame(&in, proto.Frame{Kind: proto.KindOK, Payload: header}); err != nil {
		t.Fatal(err)
	}
	for _, frame := range frames {
		if err := proto.WriteFrame(&in, frame); err != nil {
			t.Fatal(err)
		}
	}
	return &scriptedGetChannel{input: bytes.NewReader(in.Bytes())}
}

// wellFormedHeader is the GetBegin answer for a well-formed one-byte item, and that item's id.
func wellFormedHeader(t *testing.T) ([]byte, string) {
	t.Helper()
	it := Item{Kind: File, Name: "x.txt", Size: 1, SHA256: strings.Repeat("ab", 32)}
	it.ID = NewID(it.Kind, it.Name, it.SHA256)
	b, err := json.Marshal(it)
	if err != nil {
		t.Fatal(err)
	}
	return b, it.ID
}

func TestGetDistinguishesHeaderFailuresFromInterruptedStreams(t *testing.T) {
	validHeader, id := wellFormedHeader(t)
	chunk := proto.Frame{Kind: proto.KindChunk, Payload: encodeChunk(0, []byte("x"))}
	tests := []struct {
		name   string
		ctx    context.Context
		header []byte
		frames []proto.Frame
		writer interface{ Write([]byte) (int, error) }
		broken bool
	}{
		{name: "invalid header", header: []byte("{"), writer: &bytes.Buffer{}},
		{name: "cancel before stream read", ctx: canceledContext(), header: validHeader, writer: &bytes.Buffer{}, broken: true},
		{name: "unexpected frame", header: validHeader, frames: []proto.Frame{{Kind: proto.KindList}}, writer: &bytes.Buffer{}, broken: true},
		{name: "malformed chunk", header: validHeader, frames: []proto.Frame{{Kind: proto.KindChunk}}, writer: &bytes.Buffer{}, broken: true},
		{name: "out of order chunk", header: validHeader, frames: []proto.Frame{{Kind: proto.KindChunk, Payload: encodeChunk(1, []byte("x"))}}, writer: &bytes.Buffer{}, broken: true},
		{name: "writer fails", header: validHeader, frames: []proto.Frame{chunk}, writer: rejectedGetWrite{}, broken: true},
		{name: "incomplete end", header: validHeader, frames: []proto.Frame{{Kind: proto.KindPutEnd}}, writer: &bytes.Buffer{}, broken: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := tt.ctx
			if ctx == nil {
				ctx = context.Background()
			}
			c := NewClient(getResponse(t, tt.header, tt.frames...))
			_, err := c.Get(ctx, id, 0, tt.writer, nil)
			if err == nil {
				t.Fatal("Get unexpectedly succeeded")
			}
			if got := c.broken.Load(); got != tt.broken {
				t.Fatalf("broken = %v, want %v", got, tt.broken)
			}
		})
	}
}

func TestGetDoesNotReadFromAnAlreadyBrokenChannel(t *testing.T) {
	c := NewClient(&scriptedGetChannel{input: bytes.NewReader(nil)})
	c.broken.Store(true)
	if _, err := c.Get(context.Background(), "0123456789abcdef", 0, &bytes.Buffer{}, nil); !errors.Is(err, ErrBroken) {
		t.Fatalf("Get error = %v, want ErrBroken", err)
	}
}

func TestGetWriteFailureAndSuccessfulProgress(t *testing.T) {
	if _, err := NewClient(failedGetWrite{}).Get(context.Background(), "0123456789abcdef", 0, &bytes.Buffer{}, nil); err == nil {
		t.Fatal("Get must report a failed request write")
	}

	header, id := wellFormedHeader(t)
	c := NewClient(getResponse(t, header,
		proto.Frame{Kind: proto.KindChunk, Payload: encodeChunk(0, []byte("x"))},
		proto.Frame{Kind: proto.KindPutEnd},
	))
	var got bytes.Buffer
	var progress []int64
	if _, err := c.Get(context.Background(), id, 0, &got, func(done, total int64) {
		if total != 1 {
			t.Errorf("progress total = %d, want 1", total)
		}
		progress = append(progress, done)
	}); err != nil {
		t.Fatal(err)
	}
	if got.String() != "x" || len(progress) != 1 || progress[0] != 1 || c.broken.Load() {
		t.Fatalf("download = %q, progress = %v, broken = %v", got.String(), progress, c.broken.Load())
	}
}

func canceledContext() context.Context {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	return ctx
}
