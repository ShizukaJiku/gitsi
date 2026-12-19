package hub

import (
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/proto"
)

// An edge that does not open with a Hello of this protocol is not served, whatever its frames hold.
func TestHandshakeRefusals(t *testing.T) {
	for name, frame := range map[string]proto.Frame{
		"not a hello":     {Kind: proto.KindList, Payload: []byte(`{"version":1}`)},
		"another version": {Kind: proto.KindHello, Payload: []byte(`{"version":250}`)},
	} {
		if proto.Version != 1 && name == "not a hello" {
			t.Fatal("update the payload with the protocol version")
		}
		c, done := pair(t, Config{})
		go proto.WriteFrame(c, frame)
		if _, err := proto.Expect(c, proto.KindHello); err == nil {
			t.Errorf("%s was answered", name)
		}
		c.Close()
		if wait(t, done) == nil {
			t.Errorf("%s: Serve must fail", name)
		}
	}
}
