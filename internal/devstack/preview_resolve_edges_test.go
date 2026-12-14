package devstack

import (
	"context"
	"errors"
	"io"
	"os"
	"slices"
	"strings"
	"testing"
)

func TestResolveReportsComposeModelFailures(t *testing.T) {
	t.Run("compose command", func(t *testing.T) {
		e := fixture(t)
		want := errors.New("compose unavailable")
		e.Run = func(_ context.Context, _ string, _ map[string]string, _ io.Reader, args ...string) ([]byte, error) {
			if slices.Contains(args, "config") {
				return nil, want
			}
			return nil, nil
		}
		if _, err := e.Resolve(t.Context(), []string{"api"}); !errors.Is(err, want) || !strings.Contains(err.Error(), "compose group sample") {
			t.Fatalf("Resolve error = %v, want wrapped Compose failure", err)
		}
	})

	t.Run("malformed compose model", func(t *testing.T) {
		e := fixture(t)
		e.Run = func(_ context.Context, _ string, _ map[string]string, _ io.Reader, args ...string) ([]byte, error) {
			if slices.Contains(args, "config") {
				return []byte("{"), nil
			}
			return nil, nil
		}
		if _, err := e.Resolve(t.Context(), []string{"api"}); err == nil || !strings.Contains(err.Error(), "compose group sample") {
			t.Fatalf("Resolve error = %v, want malformed model error", err)
		}
	})
}

func TestPreviewMergesAppliedRootsAndReportsPrivateReadErrors(t *testing.T) {
	t.Run("merges and deduplicates requested roots", func(t *testing.T) {
		e := fixture(t)
		state := State{Applied: &Plan{Environment: "local", Requested: []string{"worker", "api"}}}
		p, err := e.Preview(t.Context(), []string{"api"}, state)
		if err != nil {
			t.Fatal(err)
		}
		if want := []string{"api", "worker"}; !slices.Equal(p.Requested, want) {
			t.Fatalf("Preview requested roots = %v, want %v", p.Requested, want)
		}
	})

	t.Run("private file read failure is reported", func(t *testing.T) {
		e := fixture(t)
		e.Manifest.Environments["local"] = Environment{Private: "../outside.env"}
		if err := os.MkdirAll(e.Work, 0o700); err != nil {
			t.Fatal(err)
		}
		p, err := e.Preview(t.Context(), []string{"api"}, State{})
		if err != nil {
			t.Fatal(err)
		}
		if !slices.ContainsFunc(p.Errors, func(problem string) bool { return strings.Contains(problem, "read private values file") }) {
			t.Fatalf("Preview errors do not include private values failure: %v", p.Errors)
		}
	})
}
