package drop

import (
	"bytes"
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/mailbox"
	"github.com/ShizukaJiku/gitsi/internal/mailview"
	"github.com/ShizukaJiku/gitsi/internal/module"
)

type outEnv struct {
	env *module.Env
	out *bytes.Buffer
}

// as makes this process the edge user@machine, the identity every session of an edge declares.
func as(t *testing.T, machine string) {
	t.Setenv("USERNAME", "me")
	t.Setenv("USER", "me")
	t.Setenv("COMPUTERNAME", machine)
}

// With mailbox.shared on the hub: what edge A sends reaches edge B and the hub, never A again, and goes once all of them took it;
// -to narrows it on both roles (#59, #48).
func TestSharedMailboxBetweenTwoEdgesAndTheHub(t *testing.T) {
	r := newRig(t)
	r.hubEnv.Config.Mailbox.Shared = true
	r.hubEnv.Config.Edges = []config.Edge{{Name: "me@A"}, {Name: "me@B"}}
	ctx := context.Background()
	list := func(env *outEnv) string {
		t.Helper()
		env.out.Reset()
		if err := r.m.take(ctx, env.env, []string{"-list"}); err != nil {
			t.Fatal(err)
		}
		return env.out.String()
	}
	edge, hub := &outEnv{r.edge, r.eOut}, &outEnv{r.hubEnv, r.hOut}

	as(t, "A")
	if err := r.m.send(ctx, r.edge, []string{r.file("report.txt", "report")}); err != nil {
		t.Fatal(err)
	}
	if got := list(edge); strings.Contains(got, "report.txt") {
		t.Fatalf("the sender gets back what it sent:\n%s", got)
	}
	as(t, "B")
	if got := list(edge); !strings.Contains(got, "report.txt") || !strings.Contains(got, "from me@A") {
		t.Fatalf("edge B does not see what A sent:\n%s", got)
	}
	if err := r.m.take(ctx, r.edge, []string{"-dir", filepath.Join(r.home, "b")}); err != nil {
		t.Fatal(err)
	}
	if readFile(t, filepath.Join(r.home, "b", "report.txt")) != "report" {
		t.Fatal("different content")
	}
	if got := list(edge); strings.Contains(got, "report.txt") {
		t.Fatalf("B took it and still lists it:\n%s", got)
	}
	if got := list(hub); !strings.Contains(got, "report.txt") {
		t.Fatalf("the hub does not see what A sent:\n%s", got)
	}
	if err := r.m.take(ctx, r.hubEnv, []string{"-dir", filepath.Join(r.home, "hub")}); err != nil {
		t.Fatal(err)
	}
	if left, _ := mailview.Store(r.hubEnv.Config).List(mailbox.Outbox); len(left) != 0 {
		t.Fatalf("everyone took it and it stays: %+v", left)
	}

	if err := r.m.send(ctx, r.hubEnv, []string{"-to", "me@B", "-text", "only b", "-name", "b.txt"}); err != nil {
		t.Fatal(err)
	}
	if err := r.m.send(ctx, r.hubEnv, []string{"-to", "me@C", "-text", "x"}); err == nil || !strings.Contains(err.Error(), "not an edge of this hub") {
		t.Fatalf("-to an unknown edge: %v", err)
	}
	as(t, "A")
	if got := list(edge); strings.Contains(got, "b.txt") {
		t.Fatalf("A sees what is for B:\n%s", got)
	}
	as(t, "b") // Windows names the machine in capitals or not
	if got := list(edge); !strings.Contains(got, "b.txt") {
		t.Fatalf("B does not see what is for it:\n%s", got)
	}

	as(t, "A")
	if err := r.m.send(ctx, r.edge, []string{"-to", "hub", "-text", "for the hub", "-name", "log.txt"}); err != nil {
		t.Fatal(err)
	}
	if in, _ := mailview.Store(r.hubEnv.Config).List(mailbox.Inbox); len(in) != 1 || in[0].Name != "log.txt" {
		t.Fatalf("-to hub stays in the hub's inbox: %+v", in)
	}
}

// Without mailbox.shared, -to says how to turn it on, on both roles.
func TestSendToNeedsTheSharedMailbox(t *testing.T) {
	r := newRig(t)
	as(t, "A")
	for _, env := range []*outEnv{{r.edge, r.eOut}, {r.hubEnv, r.hOut}} {
		err := r.m.send(context.Background(), env.env, []string{"-to", "me@B", "-text", "x"})
		if err == nil || !strings.Contains(err.Error(), "mailbox.shared on") {
			t.Fatalf("%s: %v", env.env.Config.Role, err)
		}
	}
}
