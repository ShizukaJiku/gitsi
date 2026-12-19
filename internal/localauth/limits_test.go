package localauth

import (
	"bufio"
	"strings"
	"testing"
)

// A local client can send neither a body over the limit nor an endless line.
func TestRequestLimits(t *testing.T) {
	key := NewKey()
	// the encoded line still fits in twice the limit: only the body's own limit refuses it
	if got, _, err := exchange(t, key, key, "r", "r", strings.Repeat("x", 1001), 1000); err == nil || got != nil || !strings.Contains(err.Error(), "request too large") {
		t.Fatalf("a body one byte over: %v", err)
	}
	var v any
	if err := ReadLine(bufio.NewReader(strings.NewReader(`"`+strings.Repeat("x", 100)+`"`+"\n")), &v, 50); err == nil || !strings.Contains(err.Error(), "line too long") {
		t.Fatalf("a long line: %v", err)
	}
}
