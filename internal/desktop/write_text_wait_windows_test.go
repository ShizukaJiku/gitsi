package desktop

import (
	"strings"
	"testing"
)

func TestWriteTextReturnsWhenDesktopLoopHasEnded(t *testing.T) {
	d := &Desktop{done: make(chan struct{})}
	close(d.done)

	err := d.WriteText("queued text")
	if err == nil || !strings.Contains(err.Error(), "desktop loop ended") {
		t.Fatalf("WriteText error = %v, want desktop loop ended", err)
	}
	if len(d.writes) != 1 || d.writes[0].text != "queued text" {
		t.Fatalf("queued writes = %#v", d.writes)
	}
}
