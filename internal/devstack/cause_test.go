package devstack

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestExecReportsTheCauseWithoutPrivateValues(t *testing.T) {
	_, err := Exec(t.Context(), t.TempDir(), map[string]string{"TOKEN": "s3cr3t-value"}, nil, "git", "no-such-s3cr3t-value")
	if err == nil || !strings.Contains(err.Error(), "is not a git command") {
		t.Fatalf("the failure must say why: %v", err)
	}
	if strings.Contains(err.Error(), "s3cr3t-value") {
		t.Fatalf("the failure repeats a private value: %v", err)
	}
}

// A build writes to its log, so the cause comes from there.
func TestExecReportsTheCauseOfAFailedBuild(t *testing.T) {
	env := map[string]string{"GITSI_DEVSTACK_BUILD_LOG": filepath.Join(t.TempDir(), "build.log")}
	_, err := Exec(t.Context(), t.TempDir(), env, nil, "git", "no-such-command")
	if err == nil || !strings.Contains(err.Error(), "is not a git command") {
		t.Fatalf("the failure must say why: %v", err)
	}
}

// The log is shared by a build's commands: a command that fails without writing anything must not be blamed on the output of an
// earlier one.
func TestAFailureWithoutOutputDoesNotShowAnEarlierCommandsOutput(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "build.log")
	if err := os.WriteFile(logPath, []byte("BUILD ERROR from a previous command\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	fail := []string{"sh", "-c", "exit 3"}
	if runtime.GOOS == "windows" {
		fail = []string{"cmd", "/c", "exit 3"}
	}
	_, err := Exec(t.Context(), t.TempDir(), map[string]string{"GITSI_DEVSTACK_BUILD_LOG": logPath}, nil, fail...)
	if err == nil || strings.Contains(err.Error(), "previous command") {
		t.Fatalf("the failure shows an earlier command's output: %v", err)
	}
}

func TestLogTailStartsWhereTheCommandBegan(t *testing.T) {
	p := filepath.Join(t.TempDir(), "b.log")
	if err := os.WriteFile(p, []byte("old\nnew failure\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := string(logTail(p, 4)); got != "new failure\n" {
		t.Fatalf("%q", got)
	}
	if got := logTail(p, 100); got != nil {
		t.Fatalf("nothing was written after the offset: %q", got)
	}
}
