package mailbox

import (
	"bytes"
	"errors"
	"io"
	"testing"
)

type verifyErrorReader struct{ err error }

func (r verifyErrorReader) Read([]byte) (int, error) { return 0, r.err }

func TestVerifyReportsReadSizeAndHashFailures(t *testing.T) {
	content := []byte("verified payload")
	item, err := NewItem(File, "payload.bin", bytes.NewReader(content), int64(len(content)))
	if err != nil {
		t.Fatal(err)
	}
	if err := Verify(item, bytes.NewReader(content)); err != nil {
		t.Fatalf("valid content failed verification: %v", err)
	}

	readErr := errors.New("source read failed")
	if err := Verify(item, verifyErrorReader{err: readErr}); !errors.Is(err, readErr) {
		t.Fatalf("read error = %v, want %v", err, readErr)
	}
	if err := Verify(item, bytes.NewReader(content[:len(content)-1])); err == nil {
		t.Fatal("short content passed the size check")
	}
	wrongHash := item
	wrongHash.SHA256 = "different digest"
	if err := Verify(wrongHash, bytes.NewReader(content)); !errors.Is(err, ErrHash) {
		t.Fatalf("hash mismatch = %v, want ErrHash", err)
	}
	if err := Verify(item, io.LimitReader(bytes.NewReader(content), int64(len(content)))); err != nil {
		t.Fatalf("limited valid content failed verification: %v", err)
	}
}
