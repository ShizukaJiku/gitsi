package devstackcmd

import (
	"strings"
	"testing"
)

func TestDisconnectedNamesTheUnreachableDestinations(t *testing.T) {
	if got := disconnected("dev", map[string]string{"db": "served by laptop since 10:00"}); got != "" {
		t.Fatalf("all answering = %q", got)
	}
	got := disconnected("dev", map[string]string{"soap": "no edge serves it (expected from laptop)", "db": "served by laptop since 10:00", "redis": "hub gateway unavailable"})
	if !strings.Contains(got, "edge gateway is not connected: redis, soap cannot") || !strings.Contains(got, "--env dev") {
		t.Fatalf("warning = %q", got)
	}
}
