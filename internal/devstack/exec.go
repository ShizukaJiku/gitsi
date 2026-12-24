package devstack

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/procx"
	"github.com/ShizukaJiku/gitsi/internal/winps"
)

var errCommand = errors.New("command failed")

// ExecOn labels tool requirements for a command running on the edge or hub.
func ExecOn(role string) Runner {
	return func(ctx context.Context, dir string, env map[string]string, stdin io.Reader, args ...string) ([]byte, error) {
		return execOn(ctx, role, dir, env, stdin, args...)
	}
}

// Exec runs a tool without forwarding its output, which can contain private values. A failure carries the end of the
// tool's error output, with the values passed to it hidden.
func Exec(ctx context.Context, dir string, env map[string]string, stdin io.Reader, args ...string) ([]byte, error) {
	return execOn(ctx, "local machine", dir, env, stdin, args...)
}

func execOn(ctx context.Context, role, dir string, env map[string]string, stdin io.Reader, args ...string) ([]byte, error) {
	if len(args) == 0 || args[0] == "" {
		return nil, errors.New("missing executable")
	}
	cmd := procx.Background(exec.Command(args[0], args[1:]...))
	name := strings.TrimSuffix(strings.ToLower(filepath.Base(args[0])), ".exe")
	compose := name == "docker" && (len(args) > 1 && args[1] == "compose" || len(args) > 3 && args[1] == "--context" && args[3] == "compose")
	if cmd.Err != nil {
		switch {
		case compose:
			return nil, fmt.Errorf("docker compose is required on the %s (check docker compose version): %w", role, cmd.Err)
		case name == "git":
			return nil, fmt.Errorf("git is required on the %s (check git --version): %w", role, cmd.Err)
		}
	}
	cmd.Dir, cmd.Stdin = dir, stdin
	cmd.Env = os.Environ()
	if strings.EqualFold(filepath.Base(args[0]), "powershell.exe") {
		cmd.Env = winps.Env(cmd.Env)
	}
	for key, value := range env {
		cmd.Env = append(cmd.Env, key+"="+value)
	}
	if logPath := env["GITSI_DEVSTACK_BUILD_LOG"]; logPath != "" {
		log, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			return nil, err
		}
		defer log.Close()
		var from int64 // the log is shared by the commands of a build: this one's cause starts where it began writing
		if info, err := log.Stat(); err == nil {
			from = info.Size()
		}
		cmd.Stdout, cmd.Stderr = log, log
		if err := runCancellable(ctx, cmd); err != nil {
			return nil, fmt.Errorf("%s: %w (%v): %s", filepath.Base(args[0]), errCommand, err, failureCause(logTail(logPath, from), env))
		}
		return nil, nil
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := runCancellable(ctx, cmd); err != nil {
		failure := fmt.Errorf("%s: %w (%v)", filepath.Base(args[0]), errCommand, err)
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			if compose {
				message := strings.ToLower(stderr.String())
				if strings.Contains(message, "'compose' is not a docker command") || strings.Contains(message, "unknown command: docker compose") {
					return nil, fmt.Errorf("docker compose is required on the %s (check docker compose version): %w", role, errCommand)
				}
			}
			if cause := failureCause(stderr.Bytes(), env); cause != "" {
				failure = fmt.Errorf("%w: %s", failure, cause)
			}
		}
		return nil, failure
	}
	return stdout.Bytes(), nil
}

// outputWait is how long a finished command's output is awaited when something it left running keeps it open.
const outputWait = 5 * time.Second

// runCancellable runs cmd, and ends the whole tree it started when ctx does: cancelling only the tool would leave Maven and its
// JVM, which run under cmd.exe, writing in the checkout with its lock released. What a command leaves running on success stays.
func runCancellable(ctx context.Context, cmd *exec.Cmd) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if runtime.GOOS != "windows" {
		// the tool has its own process group, so the terminal closing no longer reaches it by itself
		var forget context.CancelFunc
		ctx, forget = signal.NotifyContext(ctx, syscall.SIGHUP, syscall.SIGTERM)
		defer forget()
	}
	cmd.WaitDelay = outputWait
	stop, release, err := procx.StartGroup(cmd)
	if err != nil {
		return err
	}
	defer release()
	defer context.AfterFunc(ctx, stop)()
	err = cmd.Wait()
	if errors.Is(err, exec.ErrWaitDelay) && ctx.Err() == nil {
		return nil // the command succeeded; something it started still holds its output
	}
	return err
}

// failureCause keeps the last lines of a tool's error output, safe to show on either machine.
func failureCause(stderr []byte, env map[string]string) string { return failureTail(stderr, env, 8) }

// failureTail is failureCause with the number of lines to keep.
func failureTail(stderr []byte, env map[string]string, keep int) string {
	lines := strings.Split(redactLog(stderr, env), "\n")
	text := strings.Join(lines[max(0, len(lines)-keep):], "\n")
	return strings.ToValidUTF8(text[max(0, len(text)-2000):], "")
}

// redactLog is output from outside, with the private values hidden and no control characters.
// redactedError shows text, without the private values that err has.
type redactedError struct {
	err  error
	text string
}

func (e redactedError) Error() string { return e.text }
func (e redactedError) Unwrap() error { return e.err }

func redactLog(out []byte, env map[string]string) string {
	text := string(out)
	var private []string
	for key, value := range env {
		if len(value) >= 4 && !strings.HasPrefix(key, "GITSI_") {
			private = append(private, value)
		}
	}
	slices.SortFunc(private, func(a, b string) int { return len(b) - len(a) }) // one may hold another: what is left of it would show
	for _, value := range private {
		text = strings.ReplaceAll(text, value, "***")
	}
	text = strings.Map(func(r rune) rune {
		if r == '\t' || r == '\n' {
			return r
		}
		if r < 0x20 || r >= 0x7f && r < 0xa0 {
			return -1
		}
		return r
	}, text)
	return strings.TrimSpace(text)
}

// logTail is the end of a build log from offset from on, where the failure is: what an earlier command wrote is not this one's
// cause, and the file is not read whole.
func logTail(path string, from int64) []byte {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || info.Size() <= from {
		return nil
	}
	start := max(from, info.Size()-8<<10)
	buf := make([]byte, info.Size()-start)
	n, _ := f.ReadAt(buf, start)
	return buf[:n]
}
