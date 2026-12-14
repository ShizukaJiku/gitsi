package gateway

import "testing"

func TestSetListenerAddsAndRemovesEntries(t *testing.T) {
	listeners := map[string]listener{}
	entry := listener{Port: 9000, Network: "loopback", Consumer: "project-db", Active: "edge"}
	setListener(listeners, "project-db", entry)
	if listeners["project-db"] != entry {
		t.Fatalf("setListener did not add the listener: %+v", listeners)
	}
	setListener(listeners, "project-db", listener{})
	if _, ok := listeners["project-db"]; ok {
		t.Fatalf("setListener did not remove the zero listener: %+v", listeners)
	}
}
