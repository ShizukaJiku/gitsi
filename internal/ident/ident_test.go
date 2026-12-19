package ident

import (
	"strings"
	"testing"
)

func TestIdentities(t *testing.T) {
	long := strings.Repeat("a", 35) + "@" + strings.Repeat("h", 35) // 71 characters: a long user on a long host
	for s, want := range map[string][2]bool{                        // Valid, Named
		"dev@laptop": {true, true}, long: {true, true}, "laptop": {false, true},
		"jdoe@corp.example@host": {false, true}, "..": {false, false}, "-x": {false, false}, "": {false, false},
	} {
		if Valid(s) != want[0] || Named(s) != want[1] {
			t.Errorf("%q: Valid %v, Named %v", s, Valid(s), Named(s))
		}
	}
}
