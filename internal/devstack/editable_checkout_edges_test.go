package devstack

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestCheckoutEditableValidatesRepositoryAndDestination(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*Engine)
	}{{
		name: "unknown repository",
		edit: func(e *Engine) { delete(e.Manifest.Repositories, "app") },
	}, {
		name: "invalid repository name",
		edit: func(e *Engine) {
			e.Manifest.Repositories = map[string]Repository{"../app": {Branch: "main"}}
		},
	}, {
		name: "not a hub",
		edit: func(e *Engine) { e.Manifest.Mode = "edge" },
	}, {
		name: "bridge unavailable",
		edit: func(e *Engine) { e.Bridge = "" },
	}} {
		t.Run(tc.name, func(t *testing.T) {
			e := editableFixture(t)
			tc.edit(&e)
			if _, err := e.CheckoutEditable(t.Context(), "app", ""); err == nil || !strings.Contains(err.Error(), "editable checkout requires") {
				t.Fatalf("CheckoutEditable error = %v", err)
			}
		})
	}

	t.Run("destination already exists", func(t *testing.T) {
		e := editableFixture(t)
		dest := filepath.Join(t.TempDir(), "already-there")
		if err := os.Mkdir(dest, 0o700); err != nil {
			t.Fatal(err)
		}
		if _, err := e.CheckoutEditable(t.Context(), "app", dest); err == nil || !strings.Contains(err.Error(), "checkout path already exists") {
			t.Fatalf("CheckoutEditable error = %v", err)
		}
	})
}

func TestCheckoutEditableFetchFailureAndSuccessfulCheckout(t *testing.T) {
	t.Run("missing mirror branch", func(t *testing.T) {
		e := editableFixture(t)
		var calls []string
		e.Run = func(_ context.Context, _ string, _ map[string]string, _ io.Reader, args ...string) ([]byte, error) {
			calls = append(calls, strings.Join(args, " "))
			if slices.Contains(args, "fetch") {
				return nil, errors.New("not found")
			}
			return nil, nil
		}
		_, err := e.CheckoutEditable(t.Context(), "app", filepath.Join(t.TempDir(), "checkout"))
		if err == nil || !strings.Contains(err.Error(), "mirror branch main is unavailable") || len(calls) != 2 {
			t.Fatalf("CheckoutEditable error = %v, git calls = %v", err, calls)
		}
	})

	t.Run("creates checkout from mirror", func(t *testing.T) {
		e := editableFixture(t)
		var calls []string
		e.Run = func(_ context.Context, _ string, _ map[string]string, _ io.Reader, args ...string) ([]byte, error) {
			calls = append(calls, strings.Join(args, " "))
			if slices.Contains(args, "rev-parse") {
				return []byte("0123456789abcdef0123456789abcdef01234567\n"), nil
			}
			return nil, nil
		}
		dest := filepath.Join(t.TempDir(), "nested", "checkout")
		got, err := e.CheckoutEditable(t.Context(), "app", dest)
		if err != nil {
			t.Fatal(err)
		}
		if got.Path != dest || got.Repository != "app" || got.Branch != "main" || got.Commit != "0123456789abcdef0123456789abcdef01234567" {
			t.Fatalf("checkout result = %+v", got)
		}
		if info, err := os.Stat(dest); err != nil || !info.IsDir() {
			t.Fatalf("checkout destination missing: %v", err)
		}
		for _, command := range []string{"init", "fetch", "switch", "config", "rev-parse"} {
			if !slices.ContainsFunc(calls, func(call string) bool { return slices.Contains(strings.Fields(call), command) }) {
				t.Errorf("git command %q not called: %v", command, calls)
			}
		}
	})
}

func editableFixture(t *testing.T) Engine {
	t.Helper()
	return Engine{
		Manifest: Manifest{Mode: "hub", Repositories: map[string]Repository{"app": {Branch: "main"}}},
		Work:     t.TempDir(),
		Bridge:   t.TempDir(),
		Run: func(context.Context, string, map[string]string, io.Reader, ...string) ([]byte, error) {
			return nil, nil
		},
	}
}
