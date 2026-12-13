package watch

import (
	"fmt"
	"testing"
)

func TestAppendCappedKeepsOnlyTheNewestSeenIDs(t *testing.T) {
	ids := make([]string, maxSeen)
	for i := range ids {
		ids[i] = fmt.Sprintf("id-%d", i)
	}
	got := appendCapped(ids, "newest")
	if len(got) != maxSeen {
		t.Fatalf("kept %d IDs, want %d", len(got), maxSeen)
	}
	if got[0] != "id-1" || got[len(got)-1] != "newest" {
		t.Fatalf("retained ID range = %q..%q", got[0], got[len(got)-1])
	}

	short := appendCapped([]string{"old"}, "next")
	if len(short) != 2 || short[0] != "old" || short[1] != "next" {
		t.Fatalf("below-cap append = %v", short)
	}
}
