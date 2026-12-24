package gateway

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/testhome"
)

func TestAdminStatusAndListenerReadPaths(t *testing.T) {
	port := testhome.FreePort()
	local := fmt.Sprintf("127.0.0.1:%d", port)
	dir := t.TempDir()
	cfg := empty()
	cfg.Listeners["api"] = listener{Active: "local", Local: endpoint{Address: local}, Consumer: "web", Port: port, Network: "loopback"}
	r := &runtime{opts: Options{Directory: dir}, path: filepath.Join(dir, "state.json"), history: newHistory(dir), state: state{}.publish(cfg)}

	for _, cmd := range []Command{{Verb: "status"}, {Verb: "listener", Action: "list"}, {Verb: "listener", Action: "show", Name: "api"}} {
		if _, err := r.execute(cmd); err != nil {
			t.Fatalf("%+v: %v", cmd, err)
		}
	}
	edge := &runtime{opts: Options{Edge: true, ID: "edge-a", Directory: dir}, state: state{}.publish(empty()), edgeStatus: "ready", connected: true}
	if data, err := edge.execute(Command{Verb: "status"}); err != nil || !strings.Contains(string(data), `"role":"edge"`) || !strings.Contains(string(data), `"connected":true`) {
		t.Fatalf("edge status %s, %v", data, err)
	}
}

func TestAdminStagesListenerUpdatesAndRejectsInvalidProfiles(t *testing.T) {
	port := testhome.FreePort()
	local := fmt.Sprintf("127.0.0.1:%d", port)
	dir := t.TempDir()
	networks, err := loadNetworks("")
	if err != nil {
		t.Fatal(err)
	}
	r := &runtime{ctx: context.Background(), opts: Options{Directory: dir}, path: filepath.Join(dir, "state.json"), history: newHistory(dir), networks: networks, state: state{Trusted: map[string]string{}}.publish(empty())}
	run := func(cmd Command) {
		t.Helper()
		if _, err := r.execute(cmd); err != nil {
			t.Fatalf("%+v: %v", cmd, err)
		}
	}
	fail := func(cmd Command, want string) {
		t.Helper()
		if _, err := r.execute(cmd); err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("%+v: got %v, want %q", cmd, err, want)
		}
	}
	run(Command{Verb: "edge", Action: "trust", Name: "laptop", Token: strings.Repeat("t", 32)})
	run(Command{Verb: "listener", Action: "add", Name: "api", Port: port, Consumer: "web"})
	run(Command{Verb: "profile", Action: "set", Name: "api", Profile: "local", Address: local})
	run(Command{Verb: "profile", Action: "set", Name: "api", Profile: "edge", Edge: "laptop", Target: "api", Revision: 1})
	run(Command{Verb: "config", Action: "apply"})
	run(Command{Verb: "listener", Action: "set", Name: "api", Port: testhome.FreePort(), Network: "loopback"})
	run(Command{Verb: "config", Action: "discard"})
	fail(Command{Verb: "profile", Action: "set", Name: "api", Profile: "local", Address: "bad"}, "local profile")
	fail(Command{Verb: "profile", Action: "set", Name: "api", Profile: "edge", Edge: "bad id", Target: "api", Revision: 1}, "edge profile")
	fail(Command{Verb: "profile", Action: "set", Name: "api", Profile: "other"}, "profile must")
	run(Command{Verb: "listener", Action: "remove", Name: "api"})
	run(Command{Verb: "config", Action: "discard"})
}

func TestAdminExecuteRejectsOversizedResult(t *testing.T) {
	port := testhome.FreePort()
	local := fmt.Sprintf("127.0.0.1:%d", port)
	r := &runtime{opts: Options{Directory: t.TempDir()}, state: state{}.publish(empty())}
	for i := 0; i < 12000; i++ {
		name := "listener" + strings.Repeat("x", 1) + string(rune('a'+i%26)) + strings.Repeat("y", i/26)
		r.state.active().Listeners[name] = listener{Active: "local", Local: endpoint{Address: local}}
	}
	if _, err := r.execute(Command{Verb: "status"}); err == nil || !strings.Contains(err.Error(), "too large") {
		t.Fatalf("oversized status returned %v", err)
	}
}

func TestAdminEdgeTrustRejectsMalformedCredentials(t *testing.T) {
	dir := t.TempDir()
	r := &runtime{opts: Options{Directory: dir}, path: filepath.Join(dir, "state.json"), history: newHistory(dir), state: state{Trusted: map[string]string{}}.publish(empty())}
	for _, cmd := range []Command{
		{Verb: "edge", Action: "trust", Name: "laptop"},
		{Verb: "edge", Action: "trust", Name: "laptop", Token: "short"},
		{Verb: "edge", Action: "trust", Name: "laptop", PublicKey: "not-a-key"},
		{Verb: "edge", Action: "revoke", Name: "unknown"},
	} {
		if _, err := r.execute(cmd); err == nil {
			t.Fatalf("accepted invalid command %+v", cmd)
		}
	}
}

func TestAdminConfigApplyRejectsInvalidDraft(t *testing.T) {
	dir := t.TempDir()
	networks, err := loadNetworks("")
	if err != nil {
		t.Fatal(err)
	}
	cfg := empty()
	r := &runtime{opts: Options{Directory: dir}, path: filepath.Join(dir, "state.json"), history: newHistory(dir), networks: networks, state: state{Trusted: map[string]string{}}.publish(cfg)}
	draft := copyConfig(cfg)
	draft.Listeners["api"] = listener{Active: "edge", Remote: endpoint{Edge: "missing", Target: "api", Revision: 1}, Consumer: "web", Port: testhome.FreePort(), Network: "loopback"}
	r.state.Draft = &draft
	if _, err := r.execute(Command{Verb: "config", Action: "apply"}); err == nil || !strings.Contains(err.Error(), "untrusted edge") {
		t.Fatalf("apply returned %v", err)
	}
}
