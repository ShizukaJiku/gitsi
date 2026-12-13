package devstack

import (
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"testing"
)

func TestPrepareStopsAtSetupAndEffectiveComposeFailures(t *testing.T) {
	t.Run("setup command", func(t *testing.T) {
		e := fixture(t)
		if err := os.MkdirAll(e.Work, 0o700); err != nil {
			t.Fatal(err)
		}
		want := errors.New("setup unavailable")
		e.Manifest.Setup = []Step{{Command: []string{"setup"}}}
		p, err := e.Resolve(t.Context(), []string{"api"})
		if err != nil {
			t.Fatal(err)
		}
		e.Run = func(context.Context, string, map[string]string, io.Reader, ...string) ([]byte, error) {
			return nil, want
		}
		s := State{change: &transition{}}
		if err := e.prepare(t.Context(), &p, []string{"api"}, e, &s); !errors.Is(err, want) {
			t.Fatalf("prepare setup error = %v", err)
		}
	})

	t.Run("effective compose", func(t *testing.T) {
		e := fixture(t)
		if err := os.MkdirAll(e.Work, 0o700); err != nil {
			t.Fatal(err)
		}
		want := errors.New("compose config unavailable")
		p, err := e.Resolve(t.Context(), []string{"api"})
		if err != nil {
			t.Fatal(err)
		}
		configCalls := 0
		e.Run = func(_ context.Context, _ string, _ map[string]string, _ io.Reader, args ...string) ([]byte, error) {
			if strings.Contains(strings.Join(args, " "), "config") {
				configCalls++
				if configCalls == 1 {
					return nil, want
				}
				return []byte(fixtureModel), nil
			}
			return nil, nil
		}
		s := State{change: &transition{}}
		err = e.prepare(t.Context(), &p, []string{"api"}, e, &s)
		if !errors.Is(err, want) || !strings.Contains(err.Error(), "cannot save effective Compose configuration") {
			t.Fatalf("prepare compose error = %v", err)
		}
	})
}
