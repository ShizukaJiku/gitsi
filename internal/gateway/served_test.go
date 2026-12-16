package gateway

import (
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
