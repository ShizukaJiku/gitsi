package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/fault"
	"github.com/ShizukaJiku/gitsi/internal/module"
	"github.com/ShizukaJiku/gitsi/internal/transport"
)

// restarterEnv marks a command started by an older version of itself: when it has to change version again it ends with
// restartCode and that one starts the next, so there are never more than two processes however many updates come. The name is
// from when only watch did this: a watch of those versions starts this one with it.
const (
	restarterEnv = "GITSI_WATCH_RESTARTER"
	restartCode  = 75
)

// runChild runs gitsi in this terminal and returns its exit code (a variable in tests).
var runChild = func(args, env []string) (int, error) {
	exe, err := os.Executable() // the path, where the new version is now
	if err != nil {
		return 0, err
	}
	cmd := exec.Command(exe, args...)
	cmd.Env = env
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	err = cmd.Run()
	var xe *exec.ExitError
	if errors.As(err, &xe) {
		return xe.ExitCode(), nil
	}
	return 0, err
}

// restart runs the same command again with the version now on disk, and waits for it.
func restart(args []string, child bool, stderr io.Writer) int {
	if child {
		return restartCode
	}
	for {
		code, err := runChild(args, append(os.Environ(), restarterEnv+"=1"))
		if err != nil {
			fmt.Fprintf(stderr, "gitsi: could not start again with the new version: %v\n", err)
			return 1
		}
		if code != restartCode {
			return code
		}
	}
}

// retryFirst is the first wait of runAgain; it doubles up to a minute (a variable in tests).
var retryFirst = 5 * time.Second

// runAgain runs a command that changed version by itself: nobody is looking, so a hub that does not answer now, perhaps because
// it is being updated too, does not end it.
func runAgain(ctx context.Context, stderr io.Writer, run func() error) error {
	for wait := retryFirst; ; wait = min(2*wait, time.Minute) {
		err := run()
		fe, ok := fault.As(err)
		if !ok || fe.Kind != fault.Unreachable && fe.Kind != fault.Timeout {
			return err
		}
		fmt.Fprintf(stderr, "Not yet: %v\n", err)
		if !transport.Sleep(ctx, wait) {
			return err
		}
	}
}

func isRestart(err error) bool { return errors.Is(err, module.ErrRestart) }
