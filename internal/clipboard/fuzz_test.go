package clipboard

import (
	"encoding/base64"
	"path"
	"strings"
	"testing"
)

// Text from a clipboard never panics, and a file URI list only yields absolute paths without NUL.
func FuzzParse(f *testing.F) {
	for _, s := range []string{"file:///home/me/a.txt\r\n# comment\nfile://localhost/tmp/b%20c", "file:///a%00b", "file:relative",
		"file://other/x", "TXT:aGVsbG8=", "IMG:AAAA", "FIL:" + base64.StdEncoding.EncodeToString([]byte("C:/a\nC:/b")), "NONE", ""} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, data string) {
		_, _ = Parse(data)
		c, err := parseFiles(data)
		if err != nil {
			return
		}
		for _, p := range c.Files {
			if !path.IsAbs(p) || strings.ContainsRune(p, 0) {
				t.Fatalf("%q gave the path %q", data, p)
			}
		}
	})
}
