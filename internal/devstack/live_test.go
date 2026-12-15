package devstack

import (
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"
)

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

func TestMavenRetriesALostRepositoryLock(t *testing.T) {
	calls := 0
	e := Engine{Run: func(_ context.Context, _ string, _ map[string]string, _ io.Reader, args ...string) ([]byte, error) {
		if slices.Contains(args, "mvn") {
			if calls++; calls == 1 {
				return nil, errors.New("Could not open file channel for '.lock' after 5 attempts")
			}
		}
		return nil, nil
	}}
	// no jar is left in the empty folder, so the build ends there: what matters is that Maven ran again
	err := e.buildMaven(t.Context(), MavenImage{Java: "17"}, map[string]string{"GITSI_DEVSTACK_REPO": t.TempDir()}, nil)
	if calls != 2 || err == nil || strings.Contains(err.Error(), "file channel") {
		t.Fatalf("maven ran %d times, err=%v", calls, err)
	}
}
