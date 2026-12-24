package app

import (
	"context"
	"errors"
	"io"
	"slices"
	"testing"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/fault"
)

// Each update must not leave the old process waiting under the new one: the first one starts each version in turn, and one it
// started asks it to, instead of nesting another (#52).
func TestRestartsDoNotNest(t *testing.T) {
	old := runChild
	t.Cleanup(func() { runChild = old })
	codes, runs := []int{restartCode, restartCode, 3}, 0
	runChild = func(args, env []string) (int, error) {
		if !slices.Equal(args, []string{"-q", "watch"}) || !slices.Contains(env, restarterEnv+"=1") {
			t.Errorf("run with %v", args)
		}
		runs++
		return codes[runs-1], nil
	}
	if code := restart([]string{"-q", "watch"}, false, io.Discard); code != 3 || runs != 3 {
		t.Fatalf("code %d after %d runs", code, runs)
	}
	if code := restart([]string{"watch"}, true, io.Discard); code != restartCode || runs != 3 {
		t.Fatalf("a restarted command: code %d after %d runs", code, runs)
	}
	runChild = func([]string, []string) (int, error) { return 0, errors.New("no file") }
	if code := restart(nil, false, io.Discard); code != 1 {
		t.Fatalf("code %d", code)
	}
}

func TestACommandThatChangedVersionWaitsForTheHub(t *testing.T) {
	old := retryFirst
	retryFirst = time.Millisecond
	t.Cleanup(func() { retryFirst = old })
	tries := 0
	if err := runAgain(t.Context(), io.Discard, func() error {
		if tries++; tries < 3 {
			return &fault.Error{Kind: fault.Unreachable}
		}
		return nil
	}); err != nil || tries != 3 {
		t.Fatalf("%v after %d tries", err, tries)
	}
	for _, kind := range []fault.Kind{fault.Auth, fault.NotConfigured} {
		tries = 0
		if err := runAgain(t.Context(), io.Discard, func() error { tries++; return &fault.Error{Kind: kind} }); err == nil || tries != 1 {
			t.Fatalf("%v after %d tries", err, tries)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := runAgain(ctx, io.Discard, func() error { return &fault.Error{Kind: fault.Timeout} }); err == nil {
		t.Fatal("it must end with the user's Ctrl+C")
	}
}
