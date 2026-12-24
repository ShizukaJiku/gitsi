package devstackcmd

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/devstack"
	"github.com/ShizukaJiku/gitsi/internal/module"
)

func TestWorkspaceHubLayoutFailureIsReturned(t *testing.T) {
	t.Setenv("GITSI_DEVSTACK_HOME", "")
	env := &module.Env{Config: config.Default()}
	_, err := workspace(env, "sample", true)
	if err == nil || !strings.Contains(err.Error(), "no hub configured") {
		t.Fatalf("workspace error = %v", err)
	}
}

func TestPrintStillRunningSkipsRemoteAndVirtualComponents(t *testing.T) {
	var stdout bytes.Buffer
	env := &module.Env{Stdout: &stdout}
	state := devstack.State{Applied: &devstack.Plan{Components: []devstack.Planned{
		{Name: "remote-db", Kind: "remote", Reasons: []string{"api"}},
		{Name: "provided-secret", Kind: "virtual", Reasons: []string{"api"}},
		{Name: "cache", Kind: "service", Reasons: []string{"shared by api"}},
	}}}
	printStillRunning(env, state, nil, "sample", "dev", false)
	for _, want := range []string{"Still running: cache (shared by api)", "gitsi devstack stop --project sample --env dev"} {
		if !strings.Contains(stdout.String(), want) {
			t.Errorf("output misses %q: %s", want, stdout.String())
		}
	}
	if strings.Contains(stdout.String(), "remote-db") || strings.Contains(stdout.String(), "provided-secret") {
		t.Fatalf("non-running components appeared in output: %s", stdout.String())
	}
}

func TestPrintPlanUnroutedTargetAndBlockingResult(t *testing.T) {
	var stdout, stderr bytes.Buffer
	env := &module.Env{Stdout: &stdout, Stderr: &stderr}
	plan := devstack.Plan{
		Project: "sample", Environment: "dev",
		Components: []devstack.Planned{{Name: "db", Kind: "remote", Protocol: "postgres", Target: "db.internal", Network: "private", Port: 5432}},
		Errors:     []string{"api: required variable API_KEY is missing"},
	}
	if err := printPlan(env, plan, false, false); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stdout.String(), "postgres via db.internal (listener private:5432)") {
		t.Fatalf("unrouted target output = %q", stdout.String())
	}
	err := printPlanResult(env, plan, false, false)
	var exit *module.ExitError
	if !errors.As(err, &exit) || exit.Code != 1 {
		t.Fatalf("blocking plan error = %#v", err)
	}
}
