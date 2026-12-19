package remote

import (
	"context"
	"strings"
	"testing"
)

// A command travels inside ssh's command line: 6000 characters at most, checked by the edge and again by the hub.
func TestCommandLengthLimit(t *testing.T) {
	env := hubEnvFor(nil)
	for length, tooLong := range map[int]bool{6000: false, 6001: true} {
		command := strings.Repeat("x", length)
		err := runBG(context.Background(), env, "", "", command)
		if err == nil || strings.Contains(err.Error(), "too long") != tooLong {
			t.Errorf("edge, %d: %v", length, err)
		}
		if err := checkStart(startArgs{ID: "0123abcd", Command: command}); (err != nil) != tooLong {
			t.Errorf("hub, %d: %v", length, err)
		}
	}
}
