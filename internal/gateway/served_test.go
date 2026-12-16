package gateway

import (
	"context"
	"net"
	"testing"
	"time"
)

// The listener list says which edge serves each destination and since when, and, once it stops, until when it did (#56).
func TestListenerStatusSaysWhichEdgeServesAndSinceWhen(t *testing.T) {
	cfg := empty()
	cfg.Listeners["db"] = listener{Active: "edge", Remote: endpoint{Edge: "laptop", Target: "db", Revision: 1}, Consumer: "api", Port: 5432, Network: "loopback"}
	r := &runtime{state: state{}.publish(cfg), edges: map[string]*edgeSession{}}

	if st := r.listenerStatus()["db"]; st.Ready || st.Edge != "laptop" || st.Since != nil || st.LastServed != nil {
		t.Fatalf("never served: %+v", st)
	}
	t0 := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	catalog := map[string]offer{"db": {Consumer: "api", Revisions: []uint64{1}}}
	r.edges["laptop"] = &edgeSession{catalog: catalog}
	r.noteOffers("laptop", catalog, t0)
	r.noteOffers("laptop", catalog, t0.Add(time.Minute)) // the next heartbeat keeps the start
	if st := r.listenerStatus()["db"]; !st.Ready || st.Since == nil || !st.Since.Equal(t0) || st.LastServed != nil {
		t.Fatalf("served: %+v", st)
	}
	delete(r.edges, "laptop")
	r.noteOffers("laptop", nil, t0.Add(2*time.Minute)) // it left
	st := r.listenerStatus()["db"]
	if st.Ready || st.Since != nil || st.LastServed == nil || !st.LastServed.Equal(t0.Add(time.Minute)) {
		t.Fatalf("no longer served: %+v", st)
	}
}

// An edge's id is a key's fingerprint: the machine it declares when it registers is what status shows, and is kept after it
// leaves (#56, #58).
func TestRegisteredEdgeIsShownByItsMachine(t *testing.T) {
	server, client := net.Pipe()
	defer client.Close()
	cfg := empty()
	cfg.Listeners["db"] = listener{Active: "edge", Remote: endpoint{Edge: "ds-1", Target: "db", Revision: 1}, Consumer: "api", Port: 5432, Network: "loopback"}
	ctx, cancel := context.WithCancel(context.Background())
	r := &runtime{ctx: ctx, state: state{Trusted: map[string]string{"ds-1": "key"}}.publish(cfg), edges: map[string]*edgeSession{}}
	done := make(chan struct{})
	go func() {
		defer close(done)
		r.registerEdge(server, message{Type: "register", ID: "ds-1", Edge: "me@vpn-laptop"}, "key")
	}()
	if reply, err := read(client); err != nil || reply.Type != "ready" {
		t.Fatalf("%+v %v", reply, err)
	}
	cancel()
	client.Close()
	<-done
	r.workers.Wait()
	if got := r.listenerStatus()["db"].EdgeName; got != "me@vpn-laptop" {
		t.Fatalf("edge name = %q", got)
	}
}
