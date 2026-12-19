package completion

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf16"
)

// Windows PowerShell 5.1 writes a profile made with > as UTF-16: the block goes in, and out, in the file's own encoding.
func TestApplyKeepsAUTF16Profile(t *testing.T) {
	for name, order := range map[string]binary.ByteOrder{"little endian": binary.LittleEndian, "big endian": binary.BigEndian} {
		encode := func(s string) []byte {
			b := order.(binary.AppendByteOrder).AppendUint16(nil, 0xfeff)
			for _, u := range utf16.Encode([]rune(s)) {
				b = order.(binary.AppendByteOrder).AppendUint16(b, u)
			}
			return b
		}
		p := filepath.Join(t.TempDir(), "profile.ps1")
		mine := "$a = 'café'\r\n"
		if err := os.WriteFile(p, encode(mine), 0o644); err != nil {
			t.Fatal(err)
		}
		want := encode(mine + strings.ReplaceAll(Script, "\n", "\r\n"))
		for i, step := range []struct {
			on, changed bool
			file        []byte
		}{{true, true, want}, {true, false, want}, {false, true, encode(mine)}} {
			changed, err := Apply(p, step.on)
			got, _ := os.ReadFile(p)
			if err != nil || changed != step.changed || string(got) != string(step.file) {
				t.Fatalf("%s, step %d: changed=%v err=%v\n%q", name, i, changed, err, got)
			}
		}
	}
}
