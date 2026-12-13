package gateway

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
)

func TestDevstackTargetsKeepNewerRevisionsAndOtherOwners(t *testing.T) {
	dir := t.TempDir()
	name := DevstackListenerName("shop", "db")
	initial := empty()
	initial.Targets["manually-configured"] = target{Address: "127.0.0.1:9000", Consumer: "another-owner"}
	r := &runtime{
		opts: Options{Directory: dir, Edge: true},
		path: filepath.Join(dir, "state.json"), history: newHistory(dir),
		state: state{}.publish(initial),
	}
	run := func(targets map[string]string, retired map[string]uint64, want uint64) {
		t.Helper()
		data, err := r.execute(Command{Verb: "devstack-targets", Targets: targets, Retired: retired})
		var reply map[string]uint64
		if err != nil || json.Unmarshal(data, &reply) != nil || reply["revision"] != want {
			t.Fatalf("target command returned %s, %v, expected revision %d", data, err, want)
		}
	}
	run(map[string]string{name: "127.0.0.1:9001"}, nil, 2)
	run(map[string]string{name: "127.0.0.1:9002"}, nil, 3)
	run(nil, map[string]uint64{name: 2}, 3)
	if got := r.state.active().Targets[name].Address; got != "127.0.0.1:9002" {
		t.Fatalf("retirement of old revision changed %s", got)
	}
	run(nil, map[string]uint64{name: 3}, 4)
	if _, ok := r.state.active().Targets[name]; ok || r.state.active().Targets["manually-configured"] != initial.Targets["manually-configured"] {
		t.Fatalf("unexpected remaining targets %v", r.state.active().Targets)
	}
	for _, cmd := range []Command{
		{Verb: "devstack-targets", Targets: map[string]string{name: "missing-port"}},
		{Verb: "devstack-targets", Retired: map[string]uint64{"manually-configured": 1}},
	} {
		if _, err := r.execute(cmd); err == nil || r.state.Current != 4 {
			t.Fatalf("invalid command %+v returned %v at revision %d", cmd, err, r.state.Current)
		}
	}
}

func TestDevstackListenerRestorePreservesUnrelatedDraftChanges(t *testing.T) {
	dir := t.TempDir()
	name := DevstackListenerName("shop", "db")
	missing := DevstackListenerName("shop", "absent")
	current := &DevstackListener{Port: 9100, Network: "loopback", Edge: "laptop", Revision: 2}
	wrong := &DevstackListener{Port: 9100, Network: "loopback", Edge: "laptop", Revision: 1}
	cfg := empty()
	cfg.Listeners[name] = current.listener(name)
	r := &runtime{
		ctx: t.Context(), opts: Options{Directory: dir},
		path: filepath.Join(dir, "state.json"), history: newHistory(dir),
		state: state{}.publish(cfg),
	}
	draft := copyConfig(cfg)
	draft.Listeners["manual"] = listener{Port: 9200, Network: "loopback", Consumer: "manual", Active: "local"}
	r.state.Draft = &draft
	snapshot, err := r.execute(Command{Verb: "devstack-listeners", Action: "snapshot", Before: map[string]*DevstackListener{name: nil, missing: nil}})
	var got map[string]*DevstackListener
	if err != nil || json.Unmarshal(snapshot, &got) != nil || len(got) != 2 || got[name] == nil || *got[name] != *current || got[missing] != nil {
		t.Fatalf("snapshot %s, error %v", snapshot, err)
	}
	update := Command{
		Verb: "devstack-listeners", Action: "restore",
		Before: map[string]*DevstackListener{name: wrong},
		After:  map[string]*DevstackListener{name: nil},
	}
	if _, err := r.execute(update); err == nil || !strings.Contains(err.Error(), "changed during") {
		t.Fatalf("stale restore returned %v", err)
	}
	update.Before[name] = current
	if reply, err := r.execute(update); err != nil || string(reply) != `{"revision":2}` {
		t.Fatalf("restore returned %s, %v", reply, err)
	}
	if _, ok := r.state.active().Listeners[name]; ok {
		t.Fatal("restored listener is still active")
	}
	if r.state.Draft == nil || len(r.state.Draft.Listeners) != 1 || r.state.Draft.Listeners["manual"].Port != 9200 {
		t.Fatalf("unrelated draft changes were lost: %+v", r.state.Draft)
	}
	if reply, err := r.execute(update); err != nil || string(reply) != `{"revision":2}` {
		t.Fatalf("restore retry returned %s, %v", reply, err)
	}
}
