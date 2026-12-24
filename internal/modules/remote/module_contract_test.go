package remote

import (
	"context"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/module"
)

func TestModuleHubOperationsContract(t *testing.T) {
	m := mod{}
	if m.Name() != "remote" {
		t.Fatalf("module name = %q", m.Name())
	}
	if len(m.Commands()) != 7 {
		t.Fatalf("remote commands = %+v", m.Commands())
	}
	ops := m.HubOps()
	if len(ops) != 6 {
		t.Fatalf("hub operations count = %d, want 6", len(ops))
	}
	for _, name := range []string{"jobs.list", "jobs.logs", "jobs.stop", "jobs.start", "run.prepare", "run.get"} {
		if _, ok := module.IndexHubOps(ops)[name]; !ok {
			t.Errorf("hub operation %q is missing", name)
		}
	}
}

func TestRegisteredRunCommandUsesLiveExecutor(t *testing.T) {
	transport := &fakeEx{}
	env, out := env(t, transport)
	var run module.Command
	for _, command := range New(nil, nil).Commands() {
		if command.Name == "run" && command.Group == "" {
			run = command
			break
		}
	}
	if run.Run == nil {
		t.Fatal("run command has no handler")
	}
	if err := run.Run(context.Background(), env, []string{"echo", "ready"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(transport.cmd, "echo ready") || !strings.Contains(out.String(), "live output") {
		t.Fatalf("registered handler did not execute and stream output: command=%q output=%q", transport.cmd, out.String())
	}
}

func TestShellCommandUsesTheHubShellAndLiteralWorkingDirectory(t *testing.T) {
	for _, tc := range []struct {
		name, os, cwd, command, want string
	}{
		{"windows", "windows", `C:/work`, `echo ok`, `Set-Location -ErrorAction Stop -LiteralPath 'C:/work'; echo ok; if ($LASTEXITCODE) { exit $LASTEXITCODE } elseif (-not $?) { exit 1 }`},
		{"unix", "linux", "-project", "make test", "CDPATH='' cd './-project' || exit 1\nmake test"},
		{"unix without directory", "linux", "", "pwd", "pwd"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := shellCommand(tc.os, tc.cwd, tc.command); got != tc.want {
				t.Fatalf("shellCommand() = %q, want %q", got, tc.want)
			}
		})
	}
}
