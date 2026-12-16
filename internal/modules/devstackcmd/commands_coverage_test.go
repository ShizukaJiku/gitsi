package devstackcmd

import (
	"bytes"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/devstack"
	"github.com/ShizukaJiku/gitsi/internal/module"
)

func TestPlanAndStateOutput(t *testing.T) {
	if got := shortReasons([]string{"a", "b", "c", "d"}); !strings.Contains(got, "+1") {
		t.Fatalf("short reasons=%q", got)
	}
	if got := requiredKeys([]string{"required:A", "file:compose.env", "required:B"}); len(got) != 2 || got[0] != "A" || got[1] != "B" {
		t.Fatalf("required keys=%v", got)
	}
	var stdout, stderr bytes.Buffer
	env := &module.Env{Stdout: &stdout, Stderr: &stderr}
	tree := devstack.WorktreeVersion{Branch: "feature", Commit: "1234567890abcdef", Digest: "sha256:abc", Dirty: true}
	p := devstack.Plan{Project: "sample", Environment: "dev", Components: []devstack.Planned{
		{Name: "api", Kind: "service", Repo: "backend", Action: "build", Reasons: []string{"requested"}, Values: []string{"required:API_KEY"}},
		{Name: "db", Kind: "remote", Action: "connect", Protocol: "postgres", Target: "hub", Gateway: "proxy:5432", Network: "private", Port: 5432, Consumers: []string{"api"}},
	}, Services: map[string]devstack.ServiceVersion{"api": {Commit: tree.Commit, Branch: tree.Branch, Worktree: &tree, DebugPort: 5005}}, Errors: []string{"api: edge variable DB_ADDR is missing"}}
	if err := printPlan(env, p, false, true); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"sample (dev)", "backend/feature @", "local worktree", "JVM debugger", "postgres: api -> proxy:5432 -> listener private:5432 -> hub", "needs: API_KEY"} {
		if !strings.Contains(stdout.String(), want) {
			t.Errorf("plan output misses %q: %s", want, stdout.String())
		}
	}
	if !strings.Contains(stderr.String(), "edge") {
		t.Fatalf("doctor diagnostics missing: %s", stderr.String())
	}
	if err := printPlan(env, p, true, false); err != nil || !strings.Contains(stdout.String(), `"project": "sample"`) {
		t.Fatalf("JSON plan err=%v output=%s", err, stdout.String())
	}
	if err := printPlanResult(env, p, false, false); err == nil {
		t.Fatal("plan with errors succeeded")
	}
	stdout.Reset()
	state := devstack.State{Stage: "apply", Failure: "compose failed", Restoration: "restoring", MirrorNotices: map[string]devstack.MirrorRef{"backend": {Branch: "main", Commit: "abcdef"}}}
	if err := printState(env, state, false); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"No selection applied.", "Stage: apply", "compose failed", "Restoration: restoring", "Mirror backend/main reached abcdef"} {
		if !strings.Contains(stdout.String(), want) {
			t.Errorf("state output misses %q: %s", want, stdout.String())
		}
	}
}
