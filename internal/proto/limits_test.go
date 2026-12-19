package proto

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"strings"
	"testing"
)

// The largest legal frame passes and one byte more fails, on both ends; a cut header says so; another version is refused.
func TestFrameLimits(t *testing.T) {
	var b bytes.Buffer
	if err := WriteFrame(&b, Frame{Kind: KindChunk, Payload: make([]byte, MaxPayload)}); err != nil {
		t.Fatal(err)
	}
	if f, err := ReadFrame(&b); err != nil || len(f.Payload) != MaxPayload {
		t.Fatalf("%d %v", len(f.Payload), err)
	}
	if err := WriteFrame(io.Discard, Frame{Kind: KindChunk, Payload: make([]byte, MaxPayload+1)}); err == nil {
		t.Fatal("one byte over was written")
	}
	header := []byte{Version, byte(KindChunk), 0, 0, 0, 0}
	binary.BigEndian.PutUint32(header[2:], MaxPayload+1)
	if _, err := ReadFrame(bytes.NewReader(header)); err == nil || !strings.Contains(err.Error(), "payload too large") {
		t.Fatalf("one byte over: %v", err)
	}
	if _, err := ReadFrame(bytes.NewReader(header[:3])); err == nil || !strings.Contains(err.Error(), "middle of a header") {
		t.Fatalf("a cut header: %v", err)
	}
}

func TestHubWithAnotherVersionIsRefused(t *testing.T) {
	var answer bytes.Buffer
	if err := WriteJSON(&answer, KindHello, Hello{Version: Version + 1}); err != nil {
		t.Fatal(err)
	}
	rw := struct {
		io.Reader
		io.Writer
	}{&answer, io.Discard}
	if _, err := ClientHello(rw, Hello{}); !errors.Is(err, ErrVersion) {
		t.Fatalf("%v", err)
	}
}
