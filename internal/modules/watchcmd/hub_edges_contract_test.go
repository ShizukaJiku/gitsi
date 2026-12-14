package watchcmd

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/watch"
)

func TestEdgesMenuShowsLoadErrorAndEmptyState(t *testing.T) {
	ctx := context.Background()
	var s session
	s.edges.load(func() ([]watch.EdgeState, string) { return nil, "edge state unavailable" })
	failed := s.edgesMenu(ctx)
	if !strings.Contains(failed.Sub[1].Label, "Could not read them: edge state unavailable") || !failed.Sub[1].Disabled {
		t.Fatalf("edges menu for error = %+v", failed)
	}
	if len(failed.Sub) < 4 || failed.Sub[len(failed.Sub)-1].Label != "Publish this version to the edges..." {
		t.Fatalf("publish action missing from failed menu: %+v", failed.Sub)
	}

	s.edges.load(func() ([]watch.EdgeState, string) { return nil, "" })
	empty := s.edgesMenu(ctx)
	if empty.Label != "Edges" || len(empty.Sub) < 3 || empty.Sub[1].Label != "No edge has listened yet" || !empty.Sub[1].Disabled {
		t.Fatalf("edges menu for empty state = %+v", empty)
	}
}

func TestEdgesMenuCountsConnectedAndDisconnectedEdges(t *testing.T) {
	var s session
	s.edges.load(func() ([]watch.EdgeState, string) {
		return []watch.EdgeState{
			{Edge: "laptop", User: "ada", Version: "1.2.3", Since: time.Date(2025, 1, 1, 12, 30, 0, 0, time.UTC), Connected: true},
			{Edge: "desktop", User: "lin", Version: "1.2.2", Connected: false},
		}, ""
	})
	got := s.edgesMenu(context.Background())
	if got.Label != "Edges\t1 listening" || len(got.Sub) != 5 {
		t.Fatalf("edges menu = %+v", got)
	}
	if !strings.Contains(got.Sub[1].Label, "ada@laptop") || !strings.Contains(got.Sub[1].Label, "listening since") {
		t.Fatalf("connected edge item = %+v", got.Sub[1])
	}
	if !strings.Contains(got.Sub[2].Label, "lin@desktop") || !strings.Contains(got.Sub[2].Label, "disconnected") || !got.Sub[2].Disabled {
		t.Fatalf("disconnected edge item = %+v", got.Sub[2])
	}
}

func TestQuitHintMatchesTerminalAndTray(t *testing.T) {
	if got := (&session{}).quitHint(); got != "Ctrl+C to quit." {
		t.Fatalf("terminal quit hint = %q", got)
	}
	if got := (&session{tray: true}).quitHint(); got != "Quit it from the tray icon's menu." {
		t.Fatalf("tray quit hint = %q", got)
	}
}
