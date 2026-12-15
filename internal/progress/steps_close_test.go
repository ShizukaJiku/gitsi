package progress

import (
	"io"
	"testing"
)

// A deferred Close after an explicit one must not panic (only a console has the live timer to close).
func TestStepsCloseTwice(t *testing.T) {
	steps := New(Options{Out: io.Discard, TTY: true}).Steps()
	steps.Begin("Mirrors", "verified")
	steps.Close()
	steps.Close()
}
