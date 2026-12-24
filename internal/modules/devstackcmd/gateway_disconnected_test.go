package devstackcmd

import (
	"strings"
	"testing"
	"time"
)

func TestDisconnectedNamesTheUnreachableDestinations(t *testing.T) {
	if got := disconnected("dev", map[string]string{"db": "served by laptop since 10:00"}); got != "" {
		t.Fatalf("all answering = %q", got)
	}
	got := disconnected("dev", map[string]string{"soap": "no edge serves it (expected from laptop)", "db": "served by laptop since 10:00", "redis": "hub gateway unavailable"})
	if !strings.Contains(got, "edge gateway is not connected: redis, soap cannot") || !strings.Contains(got, "--env dev") {
		t.Fatalf("warning = %q", got)
	}
	taken := map[string]string{"db": gatewayListener{Error: "listen tcp 127.0.0.1:5432: in use"}.state(time.Now())} // no edge can solve it
	if got := disconnected("dev", taken); got != "" {
		t.Errorf("blames the edge: %q", got)
	}
	if got := blocked(taken); !strings.Contains(got, "db (listen tcp 127.0.0.1:5432: in use)") {
		t.Errorf("blocked = %q", got)
	}
}
