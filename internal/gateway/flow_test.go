package gateway

import (
	"io"
	"net"
	"strings"
	"testing"
	"time"
)

// A transfer that stops is explained on both sides: the sender has no credit left because the other side stopped reading, and
// the receiver's window is full because its own consumer stopped reading. Once the consumer reads, the data flows again.
func TestFlowTellsWhichSideStoppedReading(t *testing.T) {
	a, b := net.Pipe()
	t.Cleanup(func() { a.Close(); b.Close() })
	ma, mb := newMux(a), newMux(b)
	for _, m := range []*mux{ma, mb} {
		go m.run(func() {}, func(message) error { return nil })
	}
	sender := ma.open()
	receiver := mb.add(sender.id)

	payload := make([]byte, window+chunkSize)
	wrote := make(chan error, 1)
	go func() { _, err := sender.Write(payload); wrote <- err }()

	await := func(what string, ok func() bool) {
		t.Helper()
		for deadline := time.Now().Add(3 * time.Second); !ok(); time.Sleep(5 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("%s: sender %+v, receiver %+v", what, sender.flow(), receiver.flow())
			}
		}
	}
	await("the stall is reported", func() bool { return sender.flow().Stalled != "" && receiver.flow().Stalled != "" })
	sf, rf := sender.flow(), receiver.flow()
	if !strings.Contains(sf.Stalled, "other side stopped reading") || sf.Credit != 0 || sf.Sent != window || sf.LastData.IsZero() {
		t.Fatalf("sender: %+v", sf)
	}
	if !strings.Contains(rf.Stalled, "consumer stopped reading") || rf.Buffered != window || rf.Received != window {
		t.Fatalf("receiver: %+v", rf)
	}

	if _, err := io.ReadFull(receiver, make([]byte, len(payload))); err != nil {
		t.Fatal(err)
	}
	if err := <-wrote; err != nil {
		t.Fatal(err)
	}
	await("the flow resumes", func() bool { return sender.flow().Stalled == "" && receiver.flow().Stalled == "" })
	if f := sender.flow(); f.Sent != int64(len(payload)) {
		t.Fatalf("%+v", f)
	}
}
