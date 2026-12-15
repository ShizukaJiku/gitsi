package devstack

import "testing"

func TestLiveSetLine(t *testing.T) {
	l := newLiveSet(3, "built")
	if got := l.start("a"); got != "Now: 0/3 built, waiting a 0s" {
		t.Fatalf("got %q", got)
	}
	l.start("b")
	if got := l.finish("a"); got != "Now: 1/3 built, waiting b 0s" {
		t.Fatalf("got %q", got)
	}
	if got := l.finish("b"); got != "Now: 2/3 built" {
		t.Fatalf("got %q", got)
	}
}

func TestChangedParts(t *testing.T) {
	if got := changedParts(nil, map[string]string{"a": "1"}); got != " (nothing recorded to compare with)" {
		t.Fatalf("got %q", got)
	}
	got := changedParts(map[string]string{"a": "1", "b": "2", "gone": "x"}, map[string]string{"a": "1", "b": "3", "new": "y"})
	if got != ": b, gone, new" {
		t.Fatalf("got %q", got)
	}
}

func TestMavenSkipTestCompile(t *testing.T) {
	// the recipe's own hash must not change for the recipes that do not opt in
	if a, b := shortHash(MavenImage{Java: "17"}), shortHash(MavenImage{Java: "17", SkipTestCompile: true}); a == b {
		t.Fatal("the option must be part of the build identity")
	}
}
