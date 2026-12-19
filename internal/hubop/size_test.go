package hubop

import (
	"context"
	"io"
	"strings"
	"testing"
)

// The hub bounds what it reads from an edge before it knows what is asked: 1 MiB.
func TestRequestSizeLimit(t *testing.T) {
	request := func(size int) io.Reader {
		body := `{"v":1,"op":"nothing"}`
		return strings.NewReader(body + strings.Repeat(" ", size-len(body)))
	}
	lookup := func(string) (Handler, error) { return nil, &Error{Code: CodeUnknownOp, Message: "unknown"} }
	for size, tooLarge := range map[int]bool{1 << 20: false, 1<<20 + 1: true} {
		resp := handle(context.Background(), request(size), io.Discard, lookup)
		if resp.Error == nil || strings.Contains(resp.Error.Message, "larger than 1 MiB") != tooLarge || tooLarge && resp.Error.Code != CodeInvalid {
			t.Errorf("%d bytes: %+v", size, resp.Error)
		}
	}
}
