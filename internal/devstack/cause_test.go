package devstack

import (
	"path/filepath"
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
