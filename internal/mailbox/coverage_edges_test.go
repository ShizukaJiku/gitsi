package mailbox

import (
	"errors"
	"io"
	"strings"
	"testing"
)

type failedReaderAt struct{}

func (failedReaderAt) ReadAt([]byte, int64) (int, error) { return 0, errors.New("read failed") }

func TestItemConstructionAndValidationFailures(t *testing.T) {
	if _, err := NewItem(File, "../bad", strings.NewReader("x"), 1); err == nil {
		t.Fatal("NewItem accepted a path as a file name")
	}
	if _, err := NewItem(File, "ok.txt", failedReaderAt{}, 1); err == nil {
		t.Fatal("NewItem ignored a source read error")
	}
	if _, err := ItemFromSum(File, "../bad", strings.Repeat("a", 64), 1); err == nil {
		t.Fatal("ItemFromSum accepted a path as a file name")
	}

	good, err := ItemFromSum(File, "ok.txt", strings.Repeat("a", 64), 2)
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name string
		item Item
		max  int64
	}{
		{"kind", func() Item { x := good; x.Kind = "unknown"; return x }(), 10},
		{"name", func() Item { x := good; x.Name = "../bad"; return x }(), 10},
		{"sha", func() Item { x := good; x.SHA256 = "bad"; return x }(), 10},
		{"negative size", func() Item { x := good; x.Size = -1; return x }(), 10},
		{"too large", good, 1},
		{"id mismatch", func() Item { x := good; x.ID = "0123456789abcdef"; return x }(), 10},
		{"gzip on file", func() Item { x := good; x.Enc = EncGzip; return x }(), 10},
		{"unsupported encoding", func() Item { x := good; x.Enc = "br"; return x }(), 10},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.item.Validate(tc.max); err == nil {
				t.Fatal("invalid item passed validation")
			}
		})
	}
}

func TestDecodeChunkRejectsMissingHeader(t *testing.T) {
	if _, _, err := decodeChunk([]byte{1, 2, 3, 4, 5, 6, 7}); err == nil {
		t.Fatal("short chunk was accepted")
	}
	if off, data, err := decodeChunk(encodeChunk(9, []byte("abc"))); err != nil || off != 9 || string(data) != "abc" {
		t.Fatalf("decoded chunk = %d %q %v", off, data, err)
	}
}

var _ io.ReaderAt = failedReaderAt{}
