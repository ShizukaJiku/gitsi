package gateway

import (
	"bytes"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/proto"
)

func TestReadRejectsWrongKindMalformedAndOversizeFrames(t *testing.T) {
	cases := []struct {
		name    string
		kind    proto.Kind
		payload []byte
		want    string
	}{
		{"wrong kind", proto.KindHello, []byte(`{}`), "expected frame"},
		{"malformed JSON", proto.KindGateway, []byte("{"), "unexpected end"},
		{"too large", proto.KindGateway, bytes.Repeat([]byte("x"), (512<<10)+1), "gateway control frame too large"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var frame bytes.Buffer
			if err := proto.WriteFrame(&frame, proto.Frame{Kind: tc.kind, Payload: tc.payload}); err != nil {
				t.Fatal(err)
			}
			if _, err := read(&frame); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("read = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestReadDecodesGatewayControlMessage(t *testing.T) {
	var frame bytes.Buffer
	if err := proto.WriteJSON(&frame, proto.KindGateway, message{Type: "admin", Key: "private"}); err != nil {
		t.Fatal(err)
	}
	got, err := read(&frame)
	if err != nil || got.Type != "admin" || got.Key != "private" {
		t.Fatalf("gateway message = %#v, %v", got, err)
	}
}
