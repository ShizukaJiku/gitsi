package devstack

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/gateway"
)

func TestListenerMigrationScopesCutoverAndRestoreToEachGateway(t *testing.T) {
	const name = "db"
	key := gateway.DevstackListenerName("shop", name)
	prior := &Plan{Project: "shop", Components: []Planned{{Name: name, Kind: "remote", Port: 9100, Network: "loopback"}}}
	next := &Plan{Project: "shop", Components: []Planned{{Name: name, Kind: "remote", Port: 9200, Network: "loopback"}}}
	previous := &gateway.DevstackListener{Port: 9100, Network: "loopback", Edge: "laptop", Revision: 1}
	candidate := &gateway.DevstackListener{Port: 9200, Network: "loopback", Edge: "laptop", Revision: 2}
	old := Engine{Manifest: Manifest{Routing: &Routing{Gateway: "old"}}}
	e := Engine{Manifest: Manifest{Routing: &Routing{Gateway: "new"}}, Candidates: map[string]*gateway.DevstackListener{key: candidate}}
	type call struct {
		container string
		command   gateway.Command
	}
	var calls []call
	e.Run = func(context.Context, string, map[string]string, io.Reader, ...string) ([]byte, error) {
		return []byte("old\n"), nil // it runs, so not answering is a failure
	}
	old.Run = e.Run
	failRestore := errors.New("old gateway unavailable")
	e.Gateway = func(_ context.Context, engine Engine, cmd gateway.Command) (json.RawMessage, error) {
		container := engine.gatewayContainer()
		calls = append(calls, call{container, cmd})
		if cmd.Action == "snapshot" {
			var binding *gateway.DevstackListener
			if container == "old" {
				binding = previous
			}
			return json.Marshal(map[string]*gateway.DevstackListener{key: binding})
		}
		if cmd.Action == "restore" && container == "old" {
			return nil, failRestore
		}
		return nil, nil
	}
	changes, err := e.prepareListeners(t.Context(), old, prior, next, false)
	if err != nil || len(changes) != 2 {
		t.Fatalf("prepared changes %+v, error %v", changes, err)
	}
	if err := e.changeListeners(t.Context(), old, changes, "activate"); err != nil {
		t.Fatal(err)
	}
	if err := e.verifyListeners(t.Context(), *next); err != nil {
		t.Fatal(err)
	}
	if err := e.changeListeners(t.Context(), old, changes, "retire"); err != nil {
		t.Fatal(err)
	}
	if err := e.changeListeners(t.Context(), old, changes, "restore"); !errors.Is(err, failRestore) {
		t.Fatalf("restore returned %v", err)
	}
	bind := func(d *gateway.DevstackListener) map[string]*gateway.DevstackListener {
		return map[string]*gateway.DevstackListener{key: d}
	}
	change := func(container, action string, before, after *gateway.DevstackListener) call {
		return call{container, gateway.Command{Verb: "devstack-listeners", Action: action, Before: bind(before), After: bind(after)}}
	}
	want := []call{
		{"old", gateway.Command{Verb: "devstack-listeners", Action: "snapshot", Before: bind(nil)}},
		{"new", gateway.Command{Verb: "devstack-listeners", Action: "snapshot", Before: bind(nil)}},
		change("new", "apply", nil, candidate),
		{"new", gateway.Command{Verb: "devstack-probe", Name: key, Edge: "laptop", Revision: 2}},
		change("old", "apply", previous, nil),
		change("old", "restore", nil, previous),
		change("new", "restore", candidate, nil),
	}
	if !reflect.DeepEqual(calls, want) {
		t.Fatalf("cutover called %+v, want %+v", calls, want)
	}
}

func TestListenerPreparationRejectsIncompleteSnapshotsAndInvalidCandidates(t *testing.T) {
	name := gateway.DevstackListenerName("shop", "db")
	plan := &Plan{Project: "shop", Components: []Planned{{Name: "db", Kind: "remote", Port: 9200}}}
	e := Engine{}
	if _, err := e.prepareListeners(t.Context(), e, nil, plan, false); err == nil || !strings.Contains(err.Error(), "require a project gateway") {
		t.Fatalf("missing gateway returned %v", err)
	}
	for _, tc := range []struct {
		reply   string
		message string
	}{
		{`{}`, "did not include"},
		{`{"` + name + `":null}`, "candidate was not prepared"},
	} {
		e.Gateway = func(context.Context, Engine, gateway.Command) (json.RawMessage, error) {
			return json.RawMessage(tc.reply), nil
		}
		if _, err := e.prepareListeners(t.Context(), e, nil, plan, false); err == nil || !strings.Contains(err.Error(), tc.message) {
			t.Fatalf("prepare with %s returned %v", tc.reply, err)
		}
	}
}

// The container has to be stopped before the hub's own gateway can listen, so by then it does not answer.
func TestAStoppedGatewayHasNoListenerToRetire(t *testing.T) {
	const name = "db"
	plan := &Plan{Project: "shop", Components: []Planned{{Name: name, Kind: "remote", Port: 9100, Network: "loopback"}}}
	key := gateway.DevstackListenerName("shop", name)
	e := Engine{Manifest: Manifest{Routing: &Routing{}}, Candidates: map[string]*gateway.DevstackListener{key: {Port: 9100, Network: "loopback", Edge: "laptop", Revision: 2}}}
	silent := errors.New("container is not running")
	e.Gateway = func(_ context.Context, engine Engine, _ gateway.Command) (json.RawMessage, error) {
		if engine.gatewayContainer() == "old" {
			return nil, silent
		}
		return json.Marshal(map[string]*gateway.DevstackListener{key: nil})
	}
	own := e // from the hub's own gateway to a container: only one that does not run has nothing to retire
	own.Manifest.Routing = &Routing{Gateway: "new"}
	for failure, gone := range map[error]bool{gateway.ErrNotRunning: true, errors.New("timed out"): false} {
		own.Gateway = func(_ context.Context, engine Engine, _ gateway.Command) (json.RawMessage, error) {
			if engine.gatewayContainer() == "" {
				return nil, failure
			}
			return json.Marshal(map[string]*gateway.DevstackListener{key: nil})
		}
		if _, err := own.prepareListeners(t.Context(), Engine{Manifest: Manifest{Routing: &Routing{}}}, plan, plan, false); (err == nil) != gone {
			t.Errorf("%v: %v", failure, err)
		}
	}
	for _, c := range []struct {
		running string
		docker  error
		changes int
	}{{"", nil, 1}, {"old\n", nil, 0}, {"", errors.New("docker is down"), 0}} {
		old := Engine{Manifest: Manifest{Routing: &Routing{Gateway: "old"}}, Run: func(context.Context, string, map[string]string, io.Reader, ...string) ([]byte, error) {
			return []byte(c.running), c.docker
		}}
		changes, err := e.prepareListeners(t.Context(), old, plan, plan, false)
		if len(changes) != c.changes || (err == nil) != (c.changes == 1) || err != nil && !errors.Is(err, silent) {
			t.Errorf("%+v: %+v, %v", c, changes, err)
		}
	}
}

// An older gateway does not keep the stack from stopping, but it runs and may be this hub's: its destinations are not said to be closed.
func TestAnOlderGatewayIsNotSaidToBeStopped(t *testing.T) {
	key := gateway.DevstackListenerName("shop", "db")
	plan := &Plan{Project: "shop", Components: []Planned{{Name: "db", Kind: "remote", Port: 9100}}}
	changes := []listenerChange{{Before: map[string]*gateway.DevstackListener{key: {Port: 9100}}, After: map[string]*gateway.DevstackListener{key: nil}}}
	for failure, older := range map[error]bool{gateway.ErrNotRunning: false, fmt.Errorf("127.0.0.1:1: %w", gateway.ErrOldGateway): true} {
		var told []string
		e := Engine{Progress: func(line string) { told = append(told, line) }}
		e.Gateway = func(context.Context, Engine, gateway.Command) (json.RawMessage, error) { return nil, failure }
		if _, err := e.prepareListeners(t.Context(), e, plan, &Plan{Project: "shop"}, true); err != nil {
			t.Fatal(err)
		}
		if err := e.changeListeners(t.Context(), e, changes, "restore"); err != nil {
			t.Fatal(err)
		}
		if len(told) != 2 {
			t.Fatalf("%v: told %q", failure, told)
		}
		for _, line := range told {
			if strings.Contains(line, "is not running") == older || strings.Contains(line, "stay open") != older {
				t.Errorf("%v: told %q", failure, line)
			}
		}
	}
}
