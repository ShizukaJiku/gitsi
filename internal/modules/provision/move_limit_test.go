package provision

import (
	"strings"
	"testing"
)

// What the new hub could not unpack is refused before anything is packed or sent, naming the folders that make it too big.
func TestMoveStopsBeforeSendingMoreThanTheLimit(t *testing.T) {
	m := newMoveTest(t)
	data := m.project()
	old := moveLimit
	defer func() { moveLimit = old }()
	moveLimit = 4
	for _, dry := range []bool{true, false} {
		err := m.move(dry, true)
		if err == nil || !strings.Contains(err.Error(), "over the limit") || !strings.Contains(err.Error(), data) {
			t.Fatalf("dry=%v: %v", dry, err)
		}
	}
	if exists(m.dest.lay.Mailbox + "/inbox") {
		t.Fatal("something was sent")
	}
}
