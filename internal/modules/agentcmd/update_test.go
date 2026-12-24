package agentcmd

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/module"
)

func onUpdate(t *testing.T) chan struct{} {
	t.Helper()
	old, updated := replaced, make(chan struct{})
	replaced = func(context.Context) <-chan struct{} { return updated }
	t.Cleanup(func() { replaced = old })
	return updated
}

// An update does not cut what runs: the session changes version once it ends.
func TestOpenChangesVersionBetweenCommands(t *testing.T) {
	updated := onUpdate(t)
	o := open(t)
	env, out, _ := hubEnv()
	ran := make(chan error, 1)
	go func() { ran <- agentRun(t, env, "-shell", "sh", "echo one; sleep 1; echo two") }()
	waitFor(t, "the command starts", func() bool { return strings.Contains(o.out.String(), "| one") })
	close(updated)
	if err := <-ran; err != nil || out.String() != "one\ntwo\n" {
		t.Fatalf("the update cut the command: %v %q", err, out)
	}
	if err := o.end(t); !errors.Is(err, module.ErrRestart) {
		t.Fatalf("agent open ended with %v", err)
	}
}

func TestOpenThatAsksKeepsItsVersion(t *testing.T) {
	updated := onUpdate(t)
	o := open(t, "-ask")
	close(updated)
	waitFor(t, "the notice", func() bool { return strings.Contains(o.out.String(), "gitsi was updated") })
	o.cancel()
	if err := o.end(t); err != nil || strings.Count(o.out.String(), "gitsi was updated") != 1 {
		t.Fatalf("%v\n%s", err, o.out)
	}
}
