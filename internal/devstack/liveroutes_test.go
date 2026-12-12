package devstack

import (
	"context"
	"errors"
	"io"
	"slices"
	"testing"
)

func TestLiveRoutesReportsWhatEachNameResolvesToInsideTheConsumer(t *testing.T) {
	e := fixture(t)
	e.Manifest.Routing = &Routing{Address: "gitsi", Proxy: "gateway"}
	e.Run = func(_ context.Context, _ string, _ map[string]string, _ io.Reader, args ...string) ([]byte, error) {
		switch {
		case slices.Contains(args, "ps"):
			return []byte("cid1\n"), nil
		case slices.Contains(args, "getent") && slices.Contains(args, "gateway"):
			return []byte("10.0.0.2   gateway\n"), nil
		}
		return nil, errors.New("exit status 2")
	}
	applied := Plan{Components: []Planned{{Name: "mq", Kind: "remote", Consumers: []string{"api"}}}}
	rows := e.LiveRoutes(t.Context(), applied)
	want := []RouteRow{{"mq", "api", "gitsi", "no"}, {"mq", "api", "gateway", "10.0.0.2"}}
	if !slices.Equal(rows, want) {
		t.Fatalf("rows = %+v", rows)
	}
	e.Run = func(context.Context, string, map[string]string, io.Reader, ...string) ([]byte, error) {
		return nil, nil
	}
	if rows := e.LiveRoutes(t.Context(), applied); len(rows) != 2 || rows[0].Resolves != "cannot tell: the consumer is not running" {
		t.Fatalf("a consumer that is not running cannot be inspected: %+v", rows)
	}
}

func TestInStackDestinationsReportsBackingStatus(t *testing.T) {
	e := Engine{Manifest: Manifest{Components: map[string]Component{"broker": {Kind: "virtual", ServedBy: "svc"}}}}
	applied := Plan{Components: []Planned{{Name: "broker", Kind: "virtual"}, {Name: "svc", Compose: "app/svc"}}}
	if rows := e.InStackDestinations(applied); len(rows) != 1 || rows[0] != (DestinationRow{"broker", "svc", true}) {
		t.Fatalf("selected backing = %+v", rows)
	}
	// The destination is in the plan but its backing is not: the gap the day of the bug.
	applied.Components = []Planned{{Name: "broker", Kind: "virtual"}}
	if rows := e.InStackDestinations(applied); len(rows) != 1 || rows[0].Selected {
		t.Fatalf("missing backing must read NOT selected: %+v", rows)
	}
}
