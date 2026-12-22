package devstackcmd

import (
	"io"
	"strings"
	"testing"
)

// A value over the limit is refused: cut, it would be stored as if it were complete.
func TestReadSecretNeverCutsAValue(t *testing.T) {
	longest := strings.Repeat("x", maxSecret)
	for name, c := range map[string]struct {
		in, want string
		refused  bool
	}{
		"the longest":             {longest, longest, false},
		"the longest, one line":   {longest[2:] + "\r\n", longest[2:], false},
		"one more":                {longest + "x", "", true},
		"one more, with its line": {longest + "x\n", "", true},
		"far more":                {longest + longest, "", true},
		"only its first line":     {"first\nsecond\n", "first", false},
		"nothing":                 {"", "", true},
	} {
		if got, err := readSecret(strings.NewReader(c.in), io.Discard, ""); (err != nil) != c.refused || got != c.want {
			t.Errorf("%s: %d bytes, %v", name, len(got), err)
		}
	}
}
