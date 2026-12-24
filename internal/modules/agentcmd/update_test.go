package agentcmd

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/fault"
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

// Changed by itself, the session waits for a hub that does not answer yet, and follows it to another machine.
func TestOpenThatChangedVersionWaitsForTheHubAndFollowsIt(t *testing.T) {
	onUpdate(t)
	oldLoad, oldFirst, oldCheck := liveConfig, retryFirst, checkEvery
	role, pairing, key := config.RoleEdge, "", ""
	now := "" // the hub in the configuration on disk
	oldTerm := isTerminal
	isTerminal = func(io.Reader) bool { return true }
	t.Cleanup(func() { isTerminal = oldTerm })
	liveConfig = func() (*config.Config, error) {
		cfg := config.Default()
		cfg.Policy.AllowAgentExec, cfg.Hub.Host = true, now
		cfg.Role, cfg.Hub.Pairing, cfg.Hub.KeyFile = role, pairing, key
		return cfg, nil
	}
	retryFirst, checkEvery = time.Millisecond, 5*time.Millisecond
	t.Cleanup(func() { liveConfig, retryFirst, checkEvery = oldLoad, oldFirst, oldCheck })
	out := &buffer{}
	asked := 0
	env := &module.Env{Config: config.Default(), Transport: &fakeSSH{fail: fault.New(fault.Unreachable, "off", "")}, Stdin: strings.NewReader(""), Stdout: out, Stderr: out,
		Restarted: true, Follow: func(context.Context, *config.Config, error) (string, error) {
			if asked++; asked < 3 {
				return "", nil
			}
			return "laptop", nil
		}}
	if err := openCmd(t.Context(), env, nil); !errors.Is(err, module.ErrRestart) || asked != 3 || !strings.Contains(out.String(), "The hub is laptop now") {
		t.Fatalf("%v after asking %d times\n%s", err, asked, out)
	}
	// with -ask another process could not read the answers
	if err := openCmd(t.Context(), env, []string{"-ask"}); err == nil || errors.Is(err, module.ErrRestart) || !strings.Contains(err.Error(), "laptop now") {
		t.Fatalf("%v", err)
	}
	// watch, or another command of this machine, had followed it before
	env.Follow = func(context.Context, *config.Config, error) (string, error) { return "", nil }
	env.Config.Hub.Host, now = "desk", "laptop"
	if err := openCmd(t.Context(), env, nil); !errors.Is(err, module.ErrRestart) {
		t.Fatalf("%v", err)
	}
	// a hub that a person paired meanwhile does not get the session of another
	pairing = "other"
	if err := openCmd(t.Context(), env, nil); err == nil || !strings.Contains(err.Error(), "paired with another hub, laptop") {
		t.Fatalf("%v", err)
	}
	role = config.RoleHub
	if err := openCmd(t.Context(), env, nil); err == nil || !strings.Contains(err.Error(), "is the hub now") {
		t.Fatalf("%v", err)
	}
	// only the key changed
	role, pairing, now, key = config.RoleEdge, "", "desk", "new"
	env.Follow = func(context.Context, *config.Config, error) (string, error) { return "laptop", nil }
	if err := openCmd(t.Context(), env, []string{"-ask"}); err == nil || !strings.Contains(err.Error(), "laptop now") {
		t.Fatalf("with another key it does not follow the hub: %v", err)
	}
	// following it made this machine the hub
	key = ""
	env.Follow = func(context.Context, *config.Config, error) (string, error) {
		role = config.RoleHub
		return "this machine", nil
	}
	if err := openCmd(t.Context(), env, nil); err == nil || !strings.Contains(err.Error(), "is the hub now") {
		t.Fatalf("%v", err)
	}
	role, key = config.RoleEdge, "new"
	if err := openCmd(t.Context(), env, nil); !errors.Is(err, module.ErrRestart) || !strings.Contains(out.String(), "The login of this machine on the hub changed") {
		t.Fatalf("%v", err)
	}
	env.Config.Hub.Host, now, key = "", "", ""
	env.Follow = nil // and the idle limit goes on while it waits
	if err := openCmd(t.Context(), env, []string{"-idle", "50ms"}); err != nil || !strings.Contains(out.String(), "without commands") {
		t.Fatalf("%v\n%s", err, out)
	}
	env.Restarted = false
	if err := openCmd(t.Context(), env, nil); err == nil {
		t.Fatal("opened by hand, a hub that does not answer ends it")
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

// A session that works does not stay with a hub this machine no longer belongs to, and it closes without cutting a command.
func TestOpenClosesWhenThisMachineIsPairedWithAnotherHub(t *testing.T) {
	o := open(t)
	env, out, _ := hubEnv()
	ran := make(chan error, 1)
	go func() { ran <- agentRun(t, env, "-shell", "sh", "echo one; sleep 3; echo two") }()
	waitFor(t, "the command starts", func() bool { return strings.Contains(o.out.String(), "| one") })
	o.paired.Store(true)
	waitFor(t, "the notice", func() bool { return strings.Contains(o.out.String(), "No other command starts") })
	if err := agentRun(t, env, "-shell", "sh", "echo three"); err == nil || strings.Contains(out.String(), "three") {
		t.Fatalf("the former hub started another command: %v", err)
	}
	if err := <-ran; err != nil || out.String() != "one\ntwo\n" {
		t.Fatalf("it cut the command: %v %q", err, out)
	}
	if err := o.end(t); err == nil || !strings.Contains(err.Error(), "paired with another hub") {
		t.Fatalf("agent open ended with %v", err)
	}
}
