package devstackcmd

import (
	"strings"
	"testing"
)

func TestDisconnectedNamesTheUnreachableDestinations(t *testing.T) {
	if got := disconnected("dev", map[string]string{"db": edgeAvailable}); got != "" {
		t.Fatalf("all answering = %q", got)
	}
	got := disconnected("dev", map[string]string{"soap": "edge disconnected or target revision unavailable", "db": edgeAvailable, "redis": "hub gateway unavailable"})
	if !strings.Contains(got, "edge gateway is not connected: redis, soap cannot") || !strings.Contains(got, "--env dev") {
		t.Fatalf("warning = %q", got)
	}
}
