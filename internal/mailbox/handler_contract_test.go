package mailbox

import (
	"context"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/proto"
)

func TestHandlerRoutesOnlyMailboxFrames(t *testing.T) {
	h := &Handler{}
	for _, kind := range []proto.Kind{proto.KindPutBegin, proto.KindChunk, proto.KindPutEnd, proto.KindList, proto.KindGetBegin, proto.KindDelete} {
		if !h.Handles(kind) {
			t.Errorf("Handles(%d) = false", kind)
		}
	}
	for _, kind := range []proto.Kind{proto.KindHello, proto.KindOK, proto.KindWatch} {
		if h.Handles(kind) {
			t.Errorf("Handles(%d) = true", kind)
		}
	}
}

func TestHandlerRejectsMalformedAndOutOfSequenceFrames(t *testing.T) {
	h := &Handler{}
	for _, tc := range []struct {
		kind    proto.Kind
		payload []byte
		want    string
	}{
		{proto.KindPutBegin, []byte("{"), "invalid PutBegin"},
		{proto.KindChunk, []byte("{}"), "no upload in progress"},
		{proto.KindPutEnd, nil, "no upload in progress"},
		{proto.KindList, []byte("{"), "invalid List"},
		{proto.KindGetBegin, []byte("{"), "invalid GetBegin"},
		{proto.KindDelete, []byte("{"), "invalid Delete"},
		{proto.Kind(255), nil, "not supported"},
	} {
		t.Run(tc.want, func(t *testing.T) {
			err := h.Handle(context.Background(), proto.Frame{Kind: tc.kind, Payload: tc.payload}, &strings.Builder{})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Handle(%d) = %v, want %q", tc.kind, err, tc.want)
			}
		})
	}
}
