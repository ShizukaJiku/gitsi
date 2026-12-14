package gateway

import (
	"context"
	"fmt"
	"net"
	"strings"
	"testing"
	"time"
)

func TestValidCatalogRejectsInvalidNamesConsumersAndRevisions(t *testing.T) {
	for _, tc := range []struct {
		name    string
		catalog map[string]offer
	}{
		{"nil is empty", nil},
		{"valid", map[string]offer{"api": {Consumer: "web", Revisions: []uint64{1, 2}}}},
		{"bad target", map[string]offer{"bad/name": {Consumer: "web", Revisions: []uint64{1}}}},
		{"bad consumer", map[string]offer{"api": {Consumer: "web/name", Revisions: []uint64{1}}}},
		{"zero revision", map[string]offer{"api": {Consumer: "web", Revisions: []uint64{0}}}},
		{"too many revisions", map[string]offer{"api": {Consumer: "web", Revisions: make([]uint64, 1025)}}},
		{"too many targets", func() map[string]offer {
			tooMany := make(map[string]offer, maxEntries+1)
			for i := 0; i <= maxEntries; i++ {
				tooMany[fmt.Sprintf("target-%d", i)] = offer{Consumer: "web"}
			}
			return tooMany
		}()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			want := tc.name == "nil is empty" || tc.name == "valid"
			if got := validCatalog(tc.catalog); got != want {
				t.Fatalf("validCatalog(%+v) = %v, want %v", tc.catalog, got, want)
			}
		})
	}
}

func TestDevstackProbeRejectsInvalidScopeAndTarget(t *testing.T) {
	name := DevstackListenerName("shop", "api")
	for _, tc := range []struct {
		name string
		opts Options
		cmd  Command
	}{
		{"edge cannot probe", Options{Edge: true}, Command{Name: name, Edge: "edge-a", Revision: 1}},
		{"bad managed listener", Options{}, Command{Name: "listener", Edge: "edge-a", Revision: 1}},
		{"bad edge id", Options{}, Command{Name: name, Edge: "bad/edge", Revision: 1}},
		{"missing revision", Options{}, Command{Name: name, Edge: "edge-a"}},
		{"unavailable valid target", Options{}, Command{Name: name, Edge: "edge-a", Revision: 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := &runtime{opts: tc.opts, ctx: context.Background()}
			_, err := r.devstackProbe(tc.cmd)
			if err == nil {
				t.Fatal("invalid probe accepted")
			}
			if tc.name == "unavailable valid target" && !strings.Contains(err.Error(), "unavailable") {
				t.Fatalf("valid probe with no registered edge = %v", err)
			}
		})
	}
}

func TestCloseNewSocketsPreservesExistingAndClosesOnlyCandidates(t *testing.T) {
	old, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer old.Close()
	candidate, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	r := &runtime{sockets: map[string]net.Listener{"old": old}}
	r.closeNew(map[string]net.Listener{"old": old, "new": candidate})
	if _, err := net.DialTimeout("tcp", old.Addr().String(), 100*time.Millisecond); err != nil {
		t.Fatalf("existing socket was closed: %v", err)
	}
	if _, err := net.DialTimeout("tcp", candidate.Addr().String(), 100*time.Millisecond); err == nil {
		t.Fatal("new socket remained open")
	}
}
