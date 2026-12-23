package remote

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/hubop"
	"github.com/ShizukaJiku/gitsi/internal/machines"
	"github.com/ShizukaJiku/gitsi/internal/module"
	"github.com/ShizukaJiku/gitsi/internal/transport"
)

type fakeShell struct {
	scriptTr
	code, opened int
}

func (f *fakeShell) Shell(context.Context, io.Reader, io.Writer, io.Writer) (int, error) {
	f.opened++
	return f.code, nil
}

func TestConnectOpensAShellOnlyAtATerminal(t *testing.T) {
	tr := &fakeShell{}
	e := envWith(t, &tr.scriptTr)
	e.Transport = tr
	e.Stdout, e.Stderr = io.Discard, io.Discard
	if err := (mod{}).connect(context.Background(), e, nil); err == nil || tr.opened != 0 {
		t.Fatalf("without a terminal: %v, opened %d", err, tr.opened)
	}
	old := atTerminal
	atTerminal = func(*module.Env) bool { return true }
	t.Cleanup(func() { atTerminal = old })
	if err := (mod{}).connect(context.Background(), e, []string{"dir", "x"}); err == nil || tr.opened != 0 {
		t.Fatalf("a command belongs to run: %v", err)
	}
	if err := (mod{}).connect(context.Background(), e, nil); err != nil || tr.opened != 1 {
		t.Fatalf("%v, opened %d", err, tr.opened)
	}
	tr.code = 5
	var xe *module.ExitError
	if err := (mod{}).connect(context.Background(), e, nil); !errors.As(err, &xe) || xe.Code != 5 {
		t.Fatalf("the shell's exit code is the command's: %v", err)
	}
}

// reserveOf is a machine that can become the hub.
func reserveOf(id, alias string) machines.Machine {
	return machines.Machine{ID: strings.Repeat(id, 32), Alias: alias, Name: "ana@" + strings.ToUpper(alias), Reserve: machines.Reserve{
		Reserve: config.Reserve{Host: "192.0.2.1", Port: 22}, User: "ana", HostKey: "SHA256:" + strings.Repeat("A", 43)}}
}

// listingHub is a hub with a shell that serves ops.
type listingHub struct {
	*fakeShell
	ops map[string]module.HubOp
}

func (h listingHub) Call(ctx context.Context, _ string, in io.Reader, out, stderr io.Writer) (int, error) {
	return 0, hubop.Serve(ctx, in, out, stderr, module.HubLookup(hubEnvFor(nil), h.ops))
}

// connectTest is an edge at a terminal whose hub lists rows. It records whose shell opens.
func connectTest(t *testing.T, rows []map[string]any) (e *module.Env, hub, other *fakeShell, reached *[]string, asked *int, m mod) {
	t.Helper()
	hub, other, reached, asked = &fakeShell{}, &fakeShell{}, &[]string{}, new(int)
	e = envWith(t, &hub.scriptTr)
	e.Stdout, e.Stderr = io.Discard, io.Discard
	serve := module.HubOp{Name: "machines.list", Run: func(context.Context, *module.Env, json.RawMessage, func(hubop.Event)) (any, error) {
		*asked++
		return rows, nil
	}}
	e.HubOps[serve.Name] = serve
	e.Transport = listingHub{hub, e.HubOps}
	old := atTerminal
	atTerminal = func(*module.Env) bool { return true }
	t.Cleanup(func() { atTerminal = old })
	m.reach = func(_ context.Context, _ *config.Config, m machines.Machine) (transport.Sheller, error) {
		*reached = append(*reached, m.Label())
		return other, nil
	}
	return e, hub, other, reached, asked, m
}

func TestConnectToAnotherMachine(t *testing.T) {
	pc, late := reserveOf("a", "pc"), reserveOf("b", "late")
	rows := []map[string]any{
		{"id": strings.Repeat("c", 32), "alias": "laptop", "name": "bob@LAPTOP", "role": "hub"},
		{"id": late.ID, "alias": "late", "name": late.Name, "role": "edge", "reserve": late.Reserve},
		{"id": strings.Repeat("d", 32), "alias": "corp", "name": "eve@CORP", "role": "edge"},
	}
	e, hub, other, reached, asked, m := connectTest(t, rows)
	if _, err := machines.KeepReserves([]machines.Machine{pc}); err != nil {
		t.Fatal(err)
	}
	for _, who := range []string{"pc", "ANA@pc"} { // the hub is not asked: it may be off
		if err := m.connect(t.Context(), e, []string{who}); err != nil || !introduced([]string{who}) {
			t.Fatalf("%s: %v", who, err)
		}
	}
	if *asked != 0 || other.opened != 2 || hub.opened != 0 {
		t.Fatalf("asked %d, opened %d and %d", *asked, other.opened, hub.opened)
	}
	if err := m.connect(t.Context(), e, []string{"late"}); err != nil || introduced([]string{"late"}) || other.opened != 3 || (*reached)[2] != "late" {
		t.Fatalf("one this edge had not heard of yet: %v %v", err, *reached)
	}
	for i, who := range []string{"laptop", "hub"} {
		if err := m.connect(t.Context(), e, []string{who}); err != nil || hub.opened != i+1 || introduced([]string{who}) {
			t.Fatalf("%s is the hub: %v, opened %d", who, err, hub.opened)
		}
	}
	for who, want := range map[string]string{"corp": "gitsi agent run -edge corp", "nobody": "no machine called"} {
		if err := m.connect(t.Context(), e, []string{who}); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", who, err)
		}
	}
	if other.opened != 3 || hub.opened != 2 {
		t.Errorf("a refusal opened a shell")
	}
}

func TestConnectFromTheHub(t *testing.T) {
	e, _, other, _, _, m := connectTest(t, nil)
	e.Config.Role, e.Transport = config.RoleHub, nil
	self, err := machines.LocalID()
	if err != nil {
		t.Fatal(err)
	}
	reg, pc := machines.Of(e.Config), reserveOf("a", "pc")
	err = errors.Join(reg.See(machines.Machine{ID: self, Name: "bob@LAPTOP"}), reg.SetReserve(pc, pc.Reserve), reg.See(machines.Machine{ID: strings.Repeat("d", 32), Name: "eve@CORP"}))
	if _, rerr := reg.Rename(pc.Name, "pc"); errors.Join(err, rerr) != nil {
		t.Fatal(err, rerr)
	}
	if err := m.connect(t.Context(), e, []string{"pc"}); err != nil || other.opened != 1 {
		t.Fatalf("%v, opened %d", err, other.opened)
	}
	if got := completeMachine(t.Context(), e, nil); len(got) != 1 || got[0] != "pc" {
		t.Errorf("completion: %v", got)
	}
	for who, want := range map[string]string{"": "this machine is the hub", "hub": "that is this machine", "bob@LAPTOP": "that is this machine", "eve@CORP": "accepts no connections"} {
		var args []string
		if who != "" {
			args = []string{who}
		}
		if err := m.connect(t.Context(), e, args); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v", who, err)
		}
	}
}
