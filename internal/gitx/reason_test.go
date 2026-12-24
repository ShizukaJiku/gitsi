package gitx

import (
	"context"
	"errors"
	"testing"
)

func TestAnErrorStartsWithItsReason(t *testing.T) {
	failed := errors.New("exit status 128")
	for stderr, want := range map[string]string{
		"fatal: couldn't find remote ref dev\n": "fatal: couldn't find remote ref dev (git fetch hub: exit status 128)",
		"":                                      "git fetch hub: exit status 128",
	} {
		g := Git{Run: func(context.Context, string, ...string) (string, string, error) { return "", stderr, failed }}
		if _, err := g.Out(context.Background(), "fetch", "hub"); err == nil || err.Error() != want || !errors.Is(err, failed) {
			t.Errorf("%v, want %s", err, want)
		}
	}
}
