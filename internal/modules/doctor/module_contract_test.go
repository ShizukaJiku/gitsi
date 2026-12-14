package doctor

import (
	"context"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/module"
)

func TestModuleIdentityAndCommandContract(t *testing.T) {
	m := New()
	if got := m.Name(); got != "doctor" {
		t.Fatalf("module name = %q, want doctor", got)
	}
	commands := m.Commands()
	if len(commands) != 1 || commands[0].Name != "check" || commands[0].Run == nil || commands[0].Roles != module.Both {
		t.Fatalf("doctor commands = %#v", commands)
	}
}

func TestCheckOnEdgeRunsVerifyAndHonorsOptions(t *testing.T) {
	useDeps(t, deps(nil, netstatSample))
	e, out := statusEnv(tunnelHub{newHubTr(t)})
	if err := check(context.Background(), e, []string{"-active"}); err != nil {
		t.Fatalf("check returned %v\n%s", err, out)
	}
	if !strings.Contains(out.String(), "gitsi check") || !strings.Contains(out.String(), "Summary:") {
		t.Fatalf("edge check did not produce the verification report:\n%s", out)
	}
}
