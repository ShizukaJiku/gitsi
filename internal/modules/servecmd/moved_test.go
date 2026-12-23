package servecmd

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/config"
	server "github.com/ShizukaJiku/gitsi/internal/hub"
	"github.com/ShizukaJiku/gitsi/internal/hubop"
	"github.com/ShizukaJiku/gitsi/internal/machines"
	"github.com/ShizukaJiku/gitsi/internal/module"
	"github.com/ShizukaJiku/gitsi/internal/proto"
)

func greet(t *testing.T, cfg *config.Config, caps ...string) (proto.Frame, error) {
	t.Helper()
	var in, out bytes.Buffer
	proto.WriteJSON(proto.NewArmorWriter(&in), proto.KindHello, proto.Hello{Version: proto.Version, Agent: "edge", Caps: caps})
	env := &module.Env{Stdin: &in, Stdout: &out, Stderr: &bytes.Buffer{}, Config: cfg}
	if err := (mod{}).run(context.Background(), env, []string{"--stdio"}); err != nil {
		t.Fatal(err)
	}
	return proto.Expect(proto.NewArmorReader(&out), proto.KindHello)
}

// A machine that handed the hub over serves nothing: it says where the hub is, by the greeting and by __hub. The hub itself
// announces its term.
func TestAMachineThatIsNoLongerTheHubSaysWhichOneIs(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	edge, hub := config.Default(), config.Default()
	hub.Role = config.RoleHub
	pc := machines.Machine{ID: strings.Repeat("b", 32), Alias: "pc", Name: "ana@PC", Reserve: machines.Reserve{
		Reserve: config.Reserve{Host: "192.0.2.1", Port: 22}, User: "ana", HostKey: "SHA256:" + strings.Repeat("a", 43)}}
	if saved, err := machines.KeepMandate(machines.Mandate{Term: 1, Hub: pc}); err != nil || !saved {
		t.Fatal(saved, err)
	}

	_, err := greet(t, edge)
	var re *proto.RemoteError
	if !errors.As(err, &re) || !strings.Contains(re.Message, "it is pc now") || !strings.Contains(string(re.Moved), pc.ID) {
		t.Fatalf("greeting: %v", err)
	}
	_, err = module.HubLookup(&module.Env{Config: edge}, nil)("machines.list")
	var oe *hubop.Error
	if !errors.As(err, &oe) || oe.Code != hubop.CodeForbidden || !strings.Contains(string(oe.Moved), pc.ID) {
		t.Fatalf("__hub: %v", err)
	}

	// the hub of now copies to it when it is a reserve; for anybody else, and when it is not one, the answer is the same
	if _, err := greet(t, edge, server.ReserveCap); !errors.As(err, &re) {
		t.Fatalf("a machine that is not a reserve served: %v", err)
	}
	edge.Reserve.Host = "192.0.2.5"
	if _, err := greet(t, edge); !errors.As(err, &re) {
		t.Fatalf("a reserve served an edge: %v", err)
	}
	if f, err := greet(t, edge, server.ReserveCap); err != nil || !strings.Contains(string(f.Payload), "layout.repos") {
		t.Fatalf("a reserve must serve the hub: %s %v", f.Payload, err)
	}

	if f, err := greet(t, hub); err != nil || strings.Contains(string(f.Payload), `"term"`) {
		t.Fatalf("a hub does not announce the term of another: %s %v", f.Payload, err)
	}
	self, err := machines.LocalID()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := machines.KeepMandate(machines.Mandate{Term: 2, Hub: machines.Machine{ID: self}}); err != nil {
		t.Fatal(err)
	}
	if f, err := greet(t, hub); err != nil || !strings.Contains(string(f.Payload), `"term":"2"`) || !strings.Contains(string(f.Payload), self) {
		t.Fatalf("the hub's term: %s %v", f.Payload, err)
	}
	if saved, err := machines.KeepMandate(machines.Mandate{Term: 1, Hub: pc}); saved || err != nil {
		t.Fatalf("an older mandate replaced a later one: %v", err)
	}
}

// An edge paired by hand is no hub, also when it does not know the change of hub: what is left here nobody would read.
func TestAPairedEdgeServesNobody(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	edge := config.Default()
	edge.Role, edge.Hub = config.RoleEdge, config.Hub{Host: "192.0.2.1", User: "ana"}
	var re *proto.RemoteError
	if _, err := greet(t, edge); !errors.As(err, &re) || !strings.Contains(re.Message, "ana@192.0.2.1") {
		t.Errorf("it served: %v", err)
	}
	edge.Reserve.Host = "192.0.2.5"
	if _, err := greet(t, edge, server.ReserveCap); err != nil {
		t.Errorf("a reserve must serve the hub: %v", err)
	}
}
