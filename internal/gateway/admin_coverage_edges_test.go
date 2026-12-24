package gateway

import (
	"fmt"
	"net"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/testhome"
)

func TestAdminBasicReadAndDispatchErrors(t *testing.T) {
	dir := t.TempDir()
	r := &runtime{
		opts: Options{Directory: dir}, path: filepath.Join(dir, "state.json"),
		history: newHistory(dir), state: state{Trusted: map[string]string{}}.publish(empty()),
	}
	for _, tc := range []struct {
		cmd  Command
		want string
	}{
		{cmd: Command{Verb: "down"}},
		{cmd: Command{Verb: "connection", Action: "list"}},
		{cmd: Command{Verb: "logs"}},
		{cmd: Command{Verb: "connection", Action: "clear"}, want: "use connection list"},
		{cmd: Command{Verb: "listener", Action: "mystery", Name: "api"}, want: "use listener"},
		{cmd: Command{Verb: "not-a-command"}, want: "unknown gateway command"},
	} {
		_, err := r.perform(tc.cmd)
		if tc.want == "" && err != nil {
			t.Fatalf("%+v: %v", tc.cmd, err)
		}
		if tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
			t.Fatalf("%+v: got %v, want %q", tc.cmd, err, tc.want)
		}
	}
	edge := &runtime{opts: Options{Edge: true}, state: state{}.publish(empty())}
	if _, err := edge.perform(Command{Verb: "listener"}); err == nil || !strings.Contains(err.Error(), "requires a hub") {
		t.Fatalf("edge dispatch error = %v", err)
	}
	if _, err := edge.perform(Command{Verb: "target", Action: "show", Name: "missing"}); err == nil || !strings.Contains(err.Error(), "unknown active target") {
		t.Fatalf("target show error = %v", err)
	}
}

func TestAdminRevisionListenerAndTargetValidationEdges(t *testing.T) {
	port := testhome.FreePort()
	local := fmt.Sprintf("127.0.0.1:%d", port)
	dir := t.TempDir()
	cfg := empty()
	cfg.Listeners["api"] = listener{Active: "local", Local: endpoint{Address: local}, Consumer: "web", Port: port, Network: "loopback"}
	cfg.Targets["api"] = target{Address: "127.0.0.1:9000", Consumer: "web"}
	state := state{}.publish(cfg)
	r := &runtime{opts: Options{Directory: dir}, path: filepath.Join(dir, "state.json"), history: newHistory(dir), state: state}
	state.History[1] = copyConfig(cfg)
	state.History[0] = copyConfig(cfg) // Same target at both revisions means there is nothing to offer.
	r.state.History[1] = copyConfig(cfg)
	edge := &runtime{opts: Options{Directory: dir, Edge: true}, path: r.path, history: r.history, state: r.state}
	for _, tc := range []struct {
		cmd  Command
		want string
	}{
		{cmd: Command{Verb: "revision", Action: "show", Revision: 1}},
		{cmd: Command{Verb: "revision", Action: "rollback", Revision: 999}, want: "unknown configuration revision"},
		{cmd: Command{Verb: "revision", Action: "mystery", Revision: 1}, want: "use revision"},
		{cmd: Command{Verb: "listener", Action: "add", Name: "api", Port: port, Consumer: "web"}, want: "already exists"},
		{cmd: Command{Verb: "listener", Action: "add", Name: "new"}, want: "needs -port"},
		{cmd: Command{Verb: "listener", Action: "set", Name: "missing"}, want: "unknown listener"},
		{cmd: Command{Verb: "target", Action: "show", Name: "api"}, want: "revision is not available"},
		{cmd: Command{Verb: "target", Action: "add", Name: "api", Address: "127.0.0.1:9000", Consumer: "web"}, want: "already exists"},
		{cmd: Command{Verb: "target", Action: "add", Name: "new"}, want: "needs -address"},
		{cmd: Command{Verb: "target", Action: "set", Name: "missing"}, want: "unknown target"},
		{cmd: Command{Verb: "target", Action: "mystery", Name: "api"}, want: "use target"},
	} {
		runner := r
		if tc.cmd.Verb == "target" {
			runner = edge
		}
		_, err := runner.perform(tc.cmd)
		if tc.want == "" {
			if err != nil {
				t.Fatalf("%+v: %v", tc.cmd, err)
			}
		} else if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%+v: got %v, want %q", tc.cmd, err, tc.want)
		}
	}
}

func TestAdminRevokingEdgeClosesItsPeer(t *testing.T) {
	dir := t.TempDir()
	local, remote := net.Pipe()
	t.Cleanup(func() { _ = remote.Close() })
	r := &runtime{
		opts: Options{Directory: dir}, path: filepath.Join(dir, "state.json"), history: newHistory(dir),
		state: state{Trusted: map[string]string{"laptop": "token"}}.publish(empty()),
		edges: map[string]*edgeSession{"laptop": {socket: local}},
	}
	if _, err := r.edgeCommand(Command{Verb: "edge", Action: "revoke", Name: "laptop"}); err != nil {
		t.Fatal(err)
	}
	if _, ok := r.edges["laptop"]; ok {
		t.Fatal("revoked peer remains connected")
	}
	if _, err := remote.Write([]byte("x")); err == nil {
		t.Fatal("revoking edge left its peer socket open")
	}
	if r.state.Trusted["laptop"] != "" {
		t.Fatal("revoked edge remains trusted")
	}
}
