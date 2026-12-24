package devstackcmd

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/devstack"
	"github.com/ShizukaJiku/gitsi/internal/hubop"
	"github.com/ShizukaJiku/gitsi/internal/module"
)

func TestDevelopOpValidatesBeforeTouchingAnything(t *testing.T) {
	t.Setenv("GITSI_DEVSTACK_HOME", t.TempDir())
	base := debugArgs{Repos: []string{"orders"}, Edge: "me@pc", Base: strings.Repeat("a", 40)}
	for name, mutate := range map[string]func(*debugArgs){
		"no repos":   func(a *debugArgs) { a.Repos = nil },
		"repo path":  func(a *debugArgs) { a.Repos = []string{"../orders"} },
		"edge path":  func(a *debugArgs) { a.Edge = "../me" },
		"short base": func(a *debugArgs) { a.Base = "abc" },
		"no base":    func(a *debugArgs) { a.Base = "" },
		"patch id":   func(a *debugArgs) { a.Patch = "../../x" },
		"low port":   func(a *debugArgs) { a.Port = 80 },
		"commits":    func(a *debugArgs) { a.Commits = []string{"--all"} },
		"head":       func(a *debugArgs) { a.Head = "HEAD" },
		"branch":     func(a *debugArgs) { a.Branch = "feat/\x1b[2J" },
		"deploy":     func(a *debugArgs) { a.Action, a.Base = "deploy", "" },
		"via":        func(a *debugArgs) { a.Via = "a b" },
		"project":    func(a *debugArgs) { a.Project = "Shop" },
	} {
		a := base
		mutate(&a)
		raw, _ := json.Marshal(a)
		var he *hubop.Error
		if _, err := developOp(t.Context(), &module.Env{Stdout: io.Discard, Stderr: io.Discard}, raw, func(hubop.Event) {}); !errors.As(err, &he) || he.Code != hubop.CodeInvalid {
			t.Errorf("%s: %v", name, err)
		}
	}
	raw, _ := json.Marshal(base)
	if _, err := developOp(context.Background(), &module.Env{Stdout: io.Discard, Stderr: io.Discard}, raw, func(hubop.Event) {}); err == nil || !strings.Contains(err.Error(), "no applied service") {
		t.Fatalf("no match: %v", err)
	}
}

func TestMatchServicesByRepositoryName(t *testing.T) {
	plan := func(items ...devstack.Planned) *devstack.Plan { return &devstack.Plan{Components: items} }
	api := devstack.Planned{Name: "orders-api", Kind: "service", Repo: "orders"}
	worker := devstack.Planned{Name: "orders-worker", Kind: "service", Repo: "orders"}
	other := devstack.Planned{Name: "billing", Kind: "service", Repo: "billing"}
	projects := []appliedProject{{Name: "shop", plan: plan(api, worker, other)}, {Name: "demo", plan: plan(api)}, {Name: "idle"}}
	names := map[string]bool{"orders": true}
	if got := matchServices(projects, "", "", names, true); len(got) != 3 {
		t.Fatalf("every service of orders in every project is a candidate: %d", len(got))
	}
	if got := matchServices(projects, "shop", "orders-api", names, true); len(got) != 1 || got[0].item.Name != "orders-api" {
		t.Fatalf("--project and --service narrow it: %v", got)
	}
	if got := matchServices(projects, "", "", map[string]bool{"unknown": true}, true); len(got) != 0 {
		t.Fatalf("no match: %v", got)
	}
}
