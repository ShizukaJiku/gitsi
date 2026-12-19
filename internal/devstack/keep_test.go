package devstack

import (
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"
)

func TestKeepOnFailureLeavesTheDeploymentAndTheNextUpContinues(t *testing.T) {
	e := fixture(t)
	var calls []string
	fail := true
	run := e.Run
	e.Run = func(ctx context.Context, dir string, env map[string]string, in io.Reader, args ...string) ([]byte, error) {
		last := args[len(args)-1]
		switch {
		case slices.Contains(args, "stop"):
			calls = append(calls, "stop "+last)
		case slices.Contains(args, "--force-recreate"):
			calls = append(calls, "recreate "+last)
		case slices.Contains(args, "--wait"):
			calls = append(calls, "wait "+last)
			if fail && last == "worker" {
				return nil, errors.New("synthetic health failure")
			}
		}
		return run(ctx, dir, env, in, args...)
	}
	e.KeepOnFailure = true
	if _, err := e.Apply(t.Context(), []string{"worker"}, false); err == nil {
		t.Fatal("expected health failure")
	}
	state, err := e.Status()
	if err != nil || !state.Kept || state.Pending == nil || state.Restoration != "" || strings.Contains(strings.Join(calls, ","), "stop") {
		t.Fatalf("kept state = %+v, calls %v, %v", state, calls, err)
	}
	// The edge asks the hub to recover before every up: a kept deployment is not an interrupted one.
	if err := e.Recover(t.Context()); err != nil {
		t.Fatal(err)
	}
	if state, _ = e.Status(); !state.Kept {
		t.Fatal("recover rolled back a kept deployment")
	}
	// A retry that does not name it still includes what failed, creates it again and commits.
	fail, calls = false, nil
	state, err = e.Apply(t.Context(), nil, false)
	if err != nil || state.Kept || state.Applied == nil || !slices.Equal(state.Applied.Requested, []string{"worker"}) {
		t.Fatalf("retry = %+v, %v", state, err)
	}
	if !slices.Contains(calls, "recreate worker") || strings.Contains(strings.Join(calls, ","), "stop") {
		t.Fatalf("retry calls = %v", calls)
	}
}

func TestStopRollsAKeptDeploymentBack(t *testing.T) {
	e := fixture(t)
	var stopped []string
	run := e.Run
	e.Run = func(ctx context.Context, dir string, env map[string]string, in io.Reader, args ...string) ([]byte, error) {
		last := args[len(args)-1]
		if slices.Contains(args, "stop") {
			stopped = append(stopped, last)
		}
		if slices.Contains(args, "--wait") && last == "worker" {
			return nil, errors.New("synthetic health failure")
		}
		return run(ctx, dir, env, in, args...)
	}
	e.KeepOnFailure = true
	if _, err := e.Apply(t.Context(), []string{"worker"}, false); err == nil {
		t.Fatal("expected health failure")
	}
	state, err := e.Stop(t.Context(), nil)
	if err != nil || state.Kept || state.Pending != nil || !slices.Contains(stopped, "db") || !slices.Contains(stopped, "worker") {
		t.Fatalf("stop = %+v, stopped %v, %v", state, stopped, err)
	}
}

// A retry of a kept deployment keeps the record of what ran before the failed attempt, not what that attempt left.
func TestRetryOfAKeptDeploymentKeepsThePreviousImages(t *testing.T) {
	e := fixture(t)
	image, fail := "", false // no containers until something is deployed
	run := e.Run
	e.Run = func(ctx context.Context, dir string, env map[string]string, in io.Reader, args ...string) ([]byte, error) {
		switch joined := strings.Join(args, " "); {
		case strings.Contains(joined, " ps -aq "):
			return []byte(strings.Repeat("c1\n", min(len(image), 1))), nil
		case strings.Contains(joined, "com.docker.compose.service"):
			return []byte("db fixture/db " + image + " c1\n"), nil
		case fail && slices.Contains(args, "--wait") && args[len(args)-1] == "worker":
			return nil, errors.New("synthetic health failure")
		}
		return run(ctx, dir, env, in, args...)
	}
	e.KeepOnFailure = true
	if _, err := e.Apply(t.Context(), []string{"api"}, false); err != nil {
		t.Fatal(err)
	}
	image, fail = "sha256:good", true
	if _, err := e.Apply(t.Context(), []string{"worker"}, false); err == nil {
		t.Fatal("expected health failure")
	}
	image = "sha256:broken"
	if _, err := e.Apply(t.Context(), nil, false); err == nil {
		t.Fatal("expected health failure again")
	}
	s, err := e.Status()
	if err != nil || s.change == nil || s.change.Images["example-sample/db"].ID != "sha256:good" {
		t.Fatalf("%+v %v", s.change, err)
	}
}
