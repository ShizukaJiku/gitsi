package watchcmd

import (
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/module"
)

func TestModuleContract(t *testing.T) {
	m := New()
	if m.Name() != "watch" {
		t.Fatalf("module name = %q", m.Name())
	}
	commands := m.Commands()
	if len(commands) != 2 || commands[0].Name != "watch" || commands[0].Roles != module.Both || !commands[0].NeedsHub || commands[1].Name != "edges" || commands[1].Roles != module.Both || !commands[1].NeedsHub {
		t.Fatalf("watch module commands = %+v", commands)
	}
}
