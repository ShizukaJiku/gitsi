package gateway

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestEdgeListReportsTrustedPeersAndDisconnectedEdges(t *testing.T) {
	r := &runtime{
		state: state{Trusted: map[string]string{"connected": "key", "offline": "token"}},
		edges: map[string]*edgeSession{"connected": {socket: nil}},
	}
	got := r.edgeList()
	if len(got) != 2 || !got["connected"] || got["offline"] {
		t.Fatalf("edge list = %#v", got)
	}
}

func TestSwitchProfileLocalPublishesAndRejectsInvalidStates(t *testing.T) {
	newRuntime := func(t *testing.T, entry listener, pending bool) *runtime {
		t.Helper()
		dir := t.TempDir()
		cfg := empty()
		if entry.Consumer != "" {
			cfg.Listeners["api"] = entry
		}
		state := state{}.publish(cfg)
		if pending {
			draft := copyConfig(cfg)
			state.Draft = &draft
		}
		return &runtime{
			ctx: t.Context(), opts: Options{Edge: true, Directory: dir},
			path: filepath.Join(dir, "state.json"), history: newHistory(dir), state: state,
		}
	}

	t.Run("local switch publishes a revision", func(t *testing.T) {
		r := newRuntime(t, listener{Active: "edge", Local: endpoint{Address: "127.0.0.1:8080"}, Consumer: "web"}, false)
		value, err := r.switchProfile(Command{Verb: "switch", Name: "api", Profile: "local"})
		result, ok := value.(map[string]uint64)
		if err != nil || !ok || result["revision"] != 2 {
			t.Fatalf("switch result = %#v, %v", value, err)
		}
		if r.state.Current != 2 || r.state.active().Listeners["api"].Active != "local" || r.state.Draft != nil {
			t.Fatalf("switch did not publish local profile: %+v", r.state)
		}
		if len(r.sockets) != 0 {
			t.Fatalf("edge mode opened local listeners: %#v", r.sockets)
		}
	})

	for _, tc := range []struct {
		name    string
		entry   listener
		pending bool
		cmd     Command
		want    string
	}{
		{name: "invalid profile", cmd: Command{Verb: "switch", Name: "api", Profile: "other"}, want: "profile must be"},
		{name: "pending draft", entry: listener{Consumer: "web"}, pending: true, cmd: Command{Verb: "switch", Name: "api", Profile: "local"}, want: "pending configuration"},
		{name: "unknown listener", cmd: Command{Verb: "switch", Name: "missing", Profile: "local"}, want: "unknown listener"},
		{name: "local destination absent", entry: listener{Active: "edge", Consumer: "web"}, cmd: Command{Verb: "switch", Name: "api", Profile: "local"}, want: "only an edge destination"},
		{name: "edge destination unavailable", entry: listener{Active: "local", Local: endpoint{Address: "127.0.0.1:8080"}, Remote: endpoint{Edge: "offline", Target: "api", Revision: 1}, Consumer: "web"}, cmd: Command{Verb: "switch", Name: "api", Profile: "edge"}, want: "edge disconnected"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRuntime(t, tc.entry, tc.pending)
			_, err := r.switchProfile(tc.cmd)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("switch error = %v, want %q", err, tc.want)
			}
		})
	}
}
