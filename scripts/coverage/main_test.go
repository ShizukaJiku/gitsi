package main

import (
	"strings"
	"testing"
)

func TestProjectCoverageUnion(t *testing.T) {
	p := profile{}
	for _, input := range []string{
		"mode: atomic\np/a.go:1.1,2.1 2 0\np/unix.go:2.1,3.1 3 5\n",
		"mode: count\r\np\\a.go:1.1,2.1 2 4\r\np/win.go:1.1,2.1 1 0\r\n",
		"mode: set\np/a.go:1.1,2.1 2 0\np/unix.go:2.1,3.1 3 1\n",
	} {
		if err := p.merge(strings.NewReader(input)); err != nil {
			t.Fatal(err)
		}
	}
	var out strings.Builder
	hit, total, err := p.report(&out)
	if err != nil || hit != 5 || total != 6 || out.String() != "mode: set\np/a.go:1.1,2.1 2 1\np/unix.go:2.1,3.1 3 1\np/win.go:1.1,2.1 1 0\n" {
		t.Fatalf("%d/%d %v: %s", hit, total, err, out.String())
	}
}

func TestProjectCoverageThreshold(t *testing.T) {
	if meetsTarget(9499, 10000) || meetsTarget(0, 0) || !meetsTarget(19, 20) || !meetsTarget(20, 20) {
		t.Fatal("expected exact 95% minimum")
	}
}

func TestProjectCoverageInvalid(t *testing.T) {
	for _, input := range []string{"", "mode: atomic\n", "mode: count\nbroken\n", "mode: set\na.go:1.1,2.1 2 0\na.go:1.1,2.1 1 1\n"} {
		if err := (profile{}).merge(strings.NewReader(input)); err == nil {
			t.Errorf("accepted %q", input)
		}
	}
}
