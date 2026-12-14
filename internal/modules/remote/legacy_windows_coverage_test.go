//go:build windows

package remote

import (
	"encoding/binary"
	"testing"
)

func TestDecodeLegacyRecordUnicodeEncodings(t *testing.T) {
	if got := decodeLegacyRecord(nil); got != "" {
		t.Fatalf("empty record = %q", got)
	}
	if got := decodeLegacyRecord([]byte("\xef\xbb\xbflegacy")); got != "legacy" {
		t.Fatalf("UTF-8 BOM record = %q", got)
	}
	for _, tc := range []struct {
		name  string
		order binary.ByteOrder
		bom   []byte
	}{
		{"UTF-16LE", binary.LittleEndian, []byte{0xff, 0xfe}},
		{"UTF-16BE", binary.BigEndian, []byte{0xfe, 0xff}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := []byte{0, 0, 0, 0}
			for i, r := range []uint16{'h', 'i'} {
				tc.order.PutUint16(body[i*2:], r)
			}
			got := decodeLegacyRecord(append(tc.bom, body...))
			if got != "hi" {
				t.Fatalf("decoded record = %q", got)
			}
		})
	}
	if got := decodeLegacyRecord([]byte("plain ANSI record")); got != "plain ANSI record" {
		t.Fatalf("ANSI fallback = %q", got)
	}
}
