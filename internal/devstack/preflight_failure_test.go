package devstack

import (
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"
)

func TestPreflightReportsDockerAndComposeFailures(t *testing.T) {
	for _, tc := range []struct {
		name, failArg, want string
	}{
		{"engine unavailable", "version", "docker engine is unavailable"},
		{"compose unavailable", "compose", "docker compose is unavailable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := Engine{Env: "local", Source: t.TempDir(), Manifest: Manifest{Project: "fixture", Environments: map[string]Environment{"local": {}}}}
			e.Run = func(_ context.Context, _ string, _ map[string]string, _ io.Reader, args ...string) ([]byte, error) {
				if tc.failArg == "version" && slices.Contains(args, "version") || tc.failArg == "compose" && slices.Contains(args, "compose") {
					return nil, errors.New("fixture failure")
				}
				return []byte("ok"), nil
			}
			err := e.preflight(t.Context(), Plan{Components: []Planned{{Name: "api", Compose: "default"}}})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("preflight = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestPreflightDoesNotRequireDockerForVirtualComponents(t *testing.T) {
	e := Engine{Env: "local", Source: t.TempDir(), Manifest: Manifest{
		Project: "fixture", Environments: map[string]Environment{"local": {}},
		Components: map[string]Component{"destination": {Kind: "virtual"}},
	}}
	e.Run = func(context.Context, string, map[string]string, io.Reader, ...string) ([]byte, error) {
		t.Fatal("preflight called Docker for a virtual-only plan")
		return nil, nil
	}
	if err := e.preflight(t.Context(), Plan{Components: []Planned{{Name: "destination", Kind: "virtual"}}}); err != nil {
		t.Fatalf("virtual-only preflight: %v", err)
	}
}
