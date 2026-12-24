package app

import (
	"errors"
	"io"
	"slices"
	"testing"
)

// Each update must not leave the old process waiting under the new one: the first one starts each version in turn, and one it
// started asks it to, instead of nesting another (#52).
func TestRestartsDoNotNest(t *testing.T) {
	old := runChild
	t.Cleanup(func() { runChild = old })
	codes, runs := []int{restartCode, restartCode, 3}, 0
	runChild = func(args, env []string) (int, error) {
		if !slices.Equal(args, []string{"-q", "watch"}) || !slices.Contains(env, restarterEnv+"=1") || !slices.Contains(env, restartedEnv+"=1") {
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
