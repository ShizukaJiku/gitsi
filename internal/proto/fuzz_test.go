package proto

import (
	"bytes"
	"io"
	"testing"
)

// Whatever bytes arrive, reading a frame never panics, and a frame that was read writes back to the same frame.
func FuzzReadFrame(f *testing.F) {
	var b bytes.Buffer
	_ = WriteFrame(&b, Frame{Kind: KindChunk, Payload: []byte("seed")})
	f.Add(b.Bytes())
	f.Add([]byte{Version, byte(KindOpOut), 0, 0, 0, 2, '{', '}'})
	f.Add([]byte{})
	f.Fuzz(func(t *testing.T, data []byte) {
		fr, err := ReadFrame(bytes.NewReader(data))
		if err != nil {
			return
		}
		var out bytes.Buffer
		if err := WriteFrame(&out, fr); err != nil {
			t.Fatalf("a frame that was read cannot be written: %v", err)
		}
		back, err := ReadFrame(&out)
		if err != nil || back.Kind != fr.Kind || !bytes.Equal(back.Payload, fr.Payload) {
			t.Fatalf("round trip: %+v -> %+v (%v)", fr, back, err)
		}
	})
}

// The base64 channel never panics on what the remote shell hands over, and what the writer armors the reader restores.
func FuzzArmor(f *testing.F) {
	f.Add([]byte("hello"), []byte("aGVsbG8=\n"))
	f.Fuzz(func(t *testing.T, payload, junk []byte) {
		_, _ = io.Copy(io.Discard, NewArmorReader(bytes.NewReader(junk)))
		var wire bytes.Buffer
		if _, err := NewArmorWriter(&wire).Write(payload); err != nil {
			t.Fatal(err)
		}
		got, err := io.ReadAll(NewArmorReader(&wire))
		if err != nil || !bytes.Equal(got, payload) {
			t.Fatalf("armor round trip: %q -> %q (%v)", payload, got, err)
		}
	})
}
