package transport

import (
	"bytes"
	"testing"
)

func TestFlushWithNoPendingLineLeavesOutputUntouched(t *testing.T) {
	var output bytes.Buffer
	p := newPhases(&output)
	p.flush()
	if output.Len() != 0 {
		t.Fatalf("empty flush wrote %q", output.String())
	}

	if _, err := p.Write([]byte("debug1: Connection established.")); err != nil {
		t.Fatal(err)
	}
	p.flush()
	if output.Len() != 0 || len(p.line) != 0 {
		t.Fatalf("flush of a partial SSH diagnostic left output %q and pending line %q", output.String(), p.line)
	}
}
