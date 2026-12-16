package watchcmd

import (
	"errors"
	"slices"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/module"
)

// In a terminal, each update must not leave the old watch waiting under the new one: the first process starts each new
// version in turn, and a watch it started asks it to, instead of nesting another one (#52).
func TestTerminalRestartsDoNotNest(t *testing.T) {
	old := runWatchChild
	t.Cleanup(func() { runWatchChild = old })
	var runs [][]string
	codes := []int{restartCode, restartCode, 0}
	runWatchChild = func(exe string, env []string) (int, error) {
		runs = append(runs, env)
		code := codes[0]
		codes = codes[1:]
		return code, nil
	}
	if err := restartSelf(&module.Env{}, false); err != nil {
		t.Fatal(err)
	}
	if len(runs) != 3 || !slices.Contains(runs[0], restartEnv+"=1") {
		t.Fatalf("%d runs: %v", len(runs), runs)
	}

	// a watch started that way does not start another one: it ends and asks for the restart
	t.Setenv(restartEnv, "1")
	runs = nil
	var xe *module.ExitError
	if err := restartSelf(&module.Env{}, false); !errors.As(err, &xe) || xe.Code != restartCode || len(runs) != 0 {
		t.Fatalf("%v %d", err, len(runs))
	}
}
