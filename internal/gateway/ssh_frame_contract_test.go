package gateway

import (
	"encoding/json"
	"net"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/proto"
)

func TestCheckSSHFrameAcceptsOnlySmallGatewayRegistration(t *testing.T) {
	registration, err := json.Marshal(message{Type: "register", ID: "edge-1"})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name  string
		frame proto.Frame
		valid bool
	}{
		{"valid registration", proto.Frame{Kind: proto.KindGateway, Payload: registration}, true},
		{"wrong frame kind", proto.Frame{Kind: proto.KindGatewayData, Payload: registration}, false},
		{"oversized registration", proto.Frame{Kind: proto.KindGateway, Payload: make([]byte, 4097)}, false},
		{"invalid JSON", proto.Frame{Kind: proto.KindGateway, Payload: []byte("{")}, false},
		{"non registration message", proto.Frame{Kind: proto.KindGateway, Payload: []byte(`{"type":"admin"}`)}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := CheckSSHFrame(tc.frame)
			if (err == nil) != tc.valid {
				t.Fatalf("CheckSSHFrame() error = %v, valid = %v", err, tc.valid)
			}
		})
	}
}

func TestRegisterEdgeRejectsUntrustedCredential(t *testing.T) {
	server, client := net.Pipe()
	defer server.Close()
	defer client.Close()
	r := &runtime{state: state{Trusted: map[string]string{"edge-1": "correct"}}}
	done := make(chan struct{})
	go func() {
		defer close(done)
		r.registerEdge(server, message{Type: "register", ID: "edge-1"}, "wrong")
	}()
	reply, err := read(client)
	if err != nil {
		t.Fatal(err)
	}
	if reply.Type != "result" || reply.Failure != "its key is not the one the hub trusts for edge edge-1" {
		t.Fatalf("untrusted registration reply = %+v", reply)
	}
	<-done
	if len(r.edges) != 0 {
		t.Fatalf("untrusted edge was registered: %+v", r.edges)
	}
}
