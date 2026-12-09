package gateway

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// A tracked connection is listed while open and leaves an opened and a closed event; the history reads both log files, filters
// by connection and keeps the last 512 events.
func TestHistoryTracksListsAndReads(t *testing.T) {
	dir := t.TempDir()
	h := newHistory(dir)
	finish := h.track(logEntry{ID: "a", Destination: "db:5432"})
	if got := h.list(); len(got) != 1 || got["a"].Destination != "db:5432" || got["a"].Event != "opened" {
		t.Fatalf("%+v", got)
	}
	h.attach("gone", &stream{}) // a connection already closed is not linked
	finish("closed")
	if got := h.list(); len(got) != 0 || len(h.flows) != 0 {
		t.Fatalf("closed connections stay listed: %+v", got)
	}
	if got := readHistory(dir, "a"); len(got) != 2 || got[0].Event != "opened" || got[1].Event != "closed" || got[1].Result != "closed" {
		t.Fatalf("%+v", got)
	}

	// the previous file is read first; the result keeps the newest 512
	if err := os.Rename(filepath.Join(dir, "connections.log"), filepath.Join(dir, "connections.log.1")); err != nil {
		t.Fatal(err)
	}
	for i := range 600 {
		h.record(logEntry{ID: fmt.Sprint(i), Event: "x", At: time.Now()})
	}
	all := readHistory(dir, "")
	if len(all) != 512 || all[511].ID != "599" {
		t.Fatalf("%d events, last %+v", len(all), all[len(all)-1])
	}
	if got := readHistory(dir, "a"); len(got) != 2 {
		t.Fatalf("the previous file's events are found: %+v", got)
	}
}

// Recording a connection does not wait for the runtime's lock, which a configuration change holds while it rebinds listeners.
func TestRecordingDoesNotWaitForAConfigurationChange(t *testing.T) {
	r := &runtime{history: newHistory(t.TempDir())}
	r.mu.Lock()
	defer r.mu.Unlock()
	done := make(chan struct{})
	go func() {
		r.history.track(logEntry{ID: "a"})("closed")
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("tracking a connection waited for the runtime's lock")
	}
}
