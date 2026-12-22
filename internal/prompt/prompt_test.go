package prompt

import (
	"strings"
	"testing"
)

func TestConfirmAcceptsOnlyAnExplicitYes(t *testing.T) {
	for in, want := range map[string]bool{"y\n": true, "YES\r\n": true, " yes": true, "N\n": false, "\n": false, "": false, "yep\n": false} {
		var out strings.Builder
		if got := Confirm(strings.NewReader(in), &out, "Continue?"); got != want || out.String() != "Continue? (y/N) " {
			t.Errorf("%q: %v, asked %q", in, got, out.String())
		}
	}
	if Confirm(nil, &strings.Builder{}, "Continue?") {
		t.Error("no input is a no")
	}
}
