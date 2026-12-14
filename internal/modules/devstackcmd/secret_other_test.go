//go:build !windows

package devstackcmd

import (
	"os"
	"testing"
)

func TestConsoleHelpersRejectRegularFiles(t *testing.T) {
	f, err := os.CreateTemp(t.TempDir(), "input")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if isTerminal(f) {
		t.Fatal("regular file reported as a terminal")
	}
	if restore, ok := noEcho(f); ok || restore != nil {
		t.Fatal("regular file accepted for terminal echo control")
	}
}
