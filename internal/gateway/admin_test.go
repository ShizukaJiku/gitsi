package gateway

import (
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEdgeAdminStagesPublishesAndRollsBackTargets(t *testing.T) {
	dir := t.TempDir()
	r := &runtime{
		opts:    Options{Edge: true, Directory: dir},
		path:    filepath.Join(dir, "state.json"),
		history: newHistory(dir),
		state:   state{}.publish(empty()),
	}
	run := func(cmd Command) json.RawMessage {
		t.Helper()
		data, err := r.execute(cmd)
		if err != nil {
			t.Fatalf("%+v: %v", cmd, err)
		}
		return data
	}
	fail := func(cmd Command, want string) {
		t.Helper()
		if _, err := r.execute(cmd); err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("%+v: got %v, want %q", cmd, err, want)
		}
	}
	targetCmd := func(action, address, consumer string) Command {
		return Command{Verb: "target", Action: action, Name: "api", Address: address, Consumer: consumer}
	}
	configCmd := func(action string) Command { return Command{Verb: "config", Action: action} }
	fail(configCmd("apply"), "no pending")
	fail(targetCmd("add", "", "web"), "needs -address")
	run(targetCmd("add", "127.0.0.1:8000", "web"))
	fail(targetCmd("add", "127.0.0.1:8000", "web"), "already exists")
	fail(targetCmd("show", "", ""), "unknown active")
	if diff := run(configCmd("diff")); !strings.Contains(string(diff), `"pending":true`) {
		t.Fatalf("staged change missing from diff: %s", diff)
	}
	run(configCmd("validate"))
	if data := run(configCmd("apply")); string(data) != `{"revision":2}` {
		t.Fatalf("publish result %s", data)
	}
	if data := run(targetCmd("show", "", "")); !strings.Contains(string(data), "127.0.0.1:8000") {
		t.Fatalf("published target %s", data)
	}
	run(targetCmd("set", "127.0.0.1:8001", ""))
	run(configCmd("discard"))
	if data := run(targetCmd("list", "", "")); strings.Contains(string(data), "127.0.0.1:8001") {
		t.Fatalf("discarded target appeared in listing %s", data)
	}
	run(Command{Verb: "revision", Action: "rollback", Revision: 1})
	run(configCmd("apply"))
	fail(targetCmd("show", "", ""), "unknown active")
	if history := run(Command{Verb: "revision", Action: "list"}); string(history) != `{"active":3,"history":[1,2,3]}` {
		t.Fatalf("revision history %s", history)
	}
	if data, err := os.ReadFile(r.path); err != nil || !json.Valid(data) {
		t.Fatalf("persisted state %q, error %v", data, err)
	}
}

func TestAdminSaveFailureLeavesActiveRevisionAndDraftIntact(t *testing.T) {
	dir := t.TempDir()
	r := &runtime{
		opts:    Options{Edge: true, Directory: dir},
		path:    filepath.Join(dir, "state.json"),
		history: newHistory(dir),
		state:   state{}.publish(empty()),
	}
	if _, err := r.execute(Command{Verb: "target", Action: "add", Name: "api", Address: "127.0.0.1:8000", Consumer: "web"}); err != nil {
		t.Fatal(err)
	}
	r.path = filepath.Join(dir, "blocked")
	if err := os.Mkdir(r.path, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := r.execute(Command{Verb: "config", Action: "apply"}); err == nil {
		t.Fatal("apply succeeded despite an unwritable state path")
	}
	if r.state.Current != 1 || len(r.state.active().Targets) != 0 || r.state.Draft == nil || r.state.Draft.Targets["api"].Address != "127.0.0.1:8000" {
		t.Fatalf("failed apply changed state %+v", r.state)
	}
	r.path = filepath.Join(dir, "state.json")
	if _, err := r.execute(Command{Verb: "config", Action: "apply"}); err != nil || r.state.Current != 2 {
		t.Fatalf("retry at revision %d returned %v", r.state.Current, err)
	}
}

func TestHubAdminValidatesListenerTrustBeforeActivation(t *testing.T) {
	dir := t.TempDir()
	networks, err := loadNetworks("")
	if err != nil {
		t.Fatal(err)
	}
	r := &runtime{
		opts:     Options{Directory: dir},
		path:     filepath.Join(dir, "state.json"),
		history:  newHistory(dir),
		state:    state{Trusted: map[string]string{}}.publish(empty()),
		networks: networks,
	}
	run := func(cmd Command) json.RawMessage {
		t.Helper()
		data, err := r.execute(cmd)
		if err != nil {
			t.Fatalf("%+v: %v", cmd, err)
		}
		return data
	}
	fail := func(cmd Command, want string) {
		t.Helper()
		if _, err := r.execute(cmd); err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("%+v: got %v, want %q", cmd, err, want)
		}
	}

	run(Command{Verb: "listener", Action: "add", Name: "api", Consumer: "web", Port: 8000})
	run(Command{Verb: "profile", Action: "set", Name: "api", Profile: "local", Address: "127.0.0.1:8001"})
	run(Command{Verb: "profile", Action: "set", Name: "api", Profile: "edge", Edge: "laptop", Target: "api", Revision: 1})
	validate := Command{Verb: "config", Action: "validate"}
	fail(validate, "untrusted edge")
	run(Command{Verb: "edge", Action: "trust", Name: "laptop", Token: strings.Repeat("t", 32)})
	if status := run(Command{Verb: "edge", Action: "show", Name: "laptop"}); string(status) != `{"connected":false}` {
		t.Fatalf("unexpected edge status %s", status)
	}
	run(validate)
	run(Command{Verb: "listener", Action: "set", Name: "api", EdgeOnly: true})
	fail(validate, "unavailable")
	fail(Command{Verb: "switch", Profile: "local", Name: "api"}, "pending configuration")
	run(Command{Verb: "edge", Action: "revoke", Name: "laptop"})
	fail(Command{Verb: "edge", Action: "show", Name: "laptop"}, "unknown edge")
	run(Command{Verb: "listener", Action: "remove", Name: "api"})
	run(validate)
}

func TestGatewayCheckUsesSelectedProfileWithoutPublishing(t *testing.T) {
	socket, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer socket.Close()
	address := socket.Addr().String()
	hubConfig := empty()
	hubConfig.Listeners["api"] = listener{
		Active: "edge", Consumer: "web",
		Local:  endpoint{Address: address},
		Remote: endpoint{Edge: "laptop", Target: "api", Revision: 2},
	}
	edgeConfig := empty()
	edgeConfig.Targets["api"] = target{Address: address, Consumer: "web"}
	for _, tc := range []struct {
		name           string
		edge, disabled bool
		config         configuration
		cmd            Command
		wantError      string
	}{
		{name: "hub local profile", config: hubConfig, cmd: Command{Verb: "check", Name: "api", Profile: "local"}},
		{name: "hub active edge unavailable", config: hubConfig, cmd: Command{Verb: "check", Name: "api"}, wantError: "tcp check failed"},
		{name: "hub missing listener", config: hubConfig, cmd: Command{Verb: "check", Name: "unknown"}, wantError: "choose an active listener"},
		{name: "edge target", edge: true, config: edgeConfig, cmd: Command{Verb: "check", Name: "api"}},
		{name: "edge unknown target", edge: true, config: edgeConfig, cmd: Command{Verb: "check", Name: "unknown"}, wantError: "unknown gateway destination"},
		{name: "edge policy disabled", edge: true, disabled: true, config: edgeConfig, cmd: Command{Verb: "check", Name: "api"}, wantError: "gateway policy is disabled"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := &runtime{
				ctx:   t.Context(),
				opts:  Options{Edge: tc.edge, Allowed: func() bool { return !tc.disabled }},
				state: state{}.publish(tc.config),
			}
			data, err := r.execute(tc.cmd)
			if tc.wantError != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantError) {
					t.Fatalf("check returned %v, want %q", err, tc.wantError)
				}
			} else if err != nil || string(data) != `{"tcp":"reachable"}` {
				t.Fatalf("check returned %s, %v", data, err)
			}
			if r.state.Current != 1 || r.state.Draft != nil {
				t.Fatalf("check altered the active configuration: %+v", r.state)
			}
		})
	}
}
