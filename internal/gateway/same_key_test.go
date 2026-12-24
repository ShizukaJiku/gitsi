package gateway

import (
	"net"
	"testing"
)

// A machine's own gateway and its devstacks use the same SSH key with an id each: one does not disconnect the other.
func TestTwoEdgesWithTheSameKeyStayConnected(t *testing.T) {
	r := &runtime{ctx: t.Context(), edges: map[string]*edgeSession{}, state: state{Trusted: map[string]string{"laptop": "key", "ds-0011": "key"}}.publish(empty())}
	for _, id := range []string{"laptop", "ds-0011"} {
		server, client := net.Pipe()
		t.Cleanup(func() { client.Close() })
		go r.registerEdge(server, message{Type: "register", ID: id}, "key")
		for range 2 { // ready, and then the first state: it is registered by then
			if _, err := read(client); err != nil {
				t.Fatal(id, err)
			}
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.edges["laptop"] == nil || r.edges["ds-0011"] == nil {
		t.Fatalf("%v", r.edgeList())
	}
}
