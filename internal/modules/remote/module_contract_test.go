package remote

import (
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/module"
)

func TestModuleHubOperationsContract(t *testing.T) {
	m := mod{}
	if m.Name() != "remote" {
		t.Fatalf("module name = %q", m.Name())
	}
	if len(m.Commands()) != 6 {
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

func TestShellCommandUsesTheHubShellAndLiteralWorkingDirectory(t *testing.T) {
	for _, tc := range []struct {
		name, os, cwd, command, want string
	}{
		{"windows", "windows", `C:/work`, `echo ok`, `Set-Location -LiteralPath 'C:/work'; echo ok; if ($LASTEXITCODE) { exit $LASTEXITCODE } elseif (-not $?) { exit 1 }`},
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
