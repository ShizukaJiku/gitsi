package devstackcmd

import (
	"bytes"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/devstack"
	"github.com/ShizukaJiku/gitsi/internal/module"
)

func TestPlanShowsTheChangesAndAllShowsTheSelection(t *testing.T) {
	plan := devstack.Plan{Project: "shop", Environment: "dev",
		Components: []devstack.Planned{{Name: "api", Action: "start", Reasons: []string{"selected"}}, {Name: "db", Action: "start"}, {Name: "cache", Action: "start"}},
		Changes: []devstack.Change{{Component: "api", Action: "recreate", Reason: "variables LIMIT"}, {Component: "db", Action: "none"},
			{Component: "cache", Action: "keep"}}}
	show := func(all bool) string {
		t.Helper()
		var out bytes.Buffer
		if err := printPlanResult(&module.Env{Stdout: &out, Stderr: &out}, plan, false, all); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	got := show(false)
	if !strings.Contains(got, "shop (dev): 1 to change, 2 unchanged") || !strings.Contains(got, "recreate") || !strings.Contains(got, "variables LIMIT") || strings.Contains(got, "db") {
		t.Errorf("changes = %s", got)
	}
	if got := show(true); !strings.Contains(got, "1 to change") || !strings.Contains(got, "  db: start") {
		t.Errorf("all = %s", got)
	}
	plan.Changes = plan.Changes[1:]
	if got := show(false); strings.TrimSpace(got) != "shop (dev): 0 to change, 2 unchanged" {
		t.Errorf("no changes = %q", got)
	}
	plan.Changes = nil // a hub that does not compare yet
	if got := show(false); !strings.Contains(got, "  db: start") || strings.Contains(got, "to change") {
		t.Errorf("unknown changes = %s", got)
	}
}
