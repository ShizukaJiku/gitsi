package devstack

import (
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"
)

func TestResolveVersionsValidatesRemoteBranchAndPinnedMirror(t *testing.T) {
	const (
		first  = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		second = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	)
	t.Run("origin must return the requested branch", func(t *testing.T) {
		e := fixture(t)
		e.Manifest.Repositories = map[string]Repository{"api": {Origin: "https://example.invalid/api", Branch: "main"}}
		e.Run = func(context.Context, string, map[string]string, io.Reader, ...string) ([]byte, error) {
			return []byte(first + "\trefs/heads/other\n"), nil
		}
		p := Plan{Revisions: map[string]string{"api": ""}}
		if err := e.ResolveVersions(t.Context(), &p); err == nil || !strings.Contains(err.Error(), "origin did not return the selected branch main") {
			t.Fatalf("wrong origin branch error = %v", err)
		}
	})

	t.Run("mirror must still match the planned commit", func(t *testing.T) {
		e := fixture(t)
		e.Bridge = t.TempDir()
		e.Manifest.Mode = "hub"
		e.Manifest.Repositories = map[string]Repository{"api": {Origin: "https://example.invalid/api", Branch: "main"}}
		e.Run = func(_ context.Context, _ string, _ map[string]string, _ io.Reader, args ...string) ([]byte, error) {
			if !slices.Contains(args, "--git-dir") || !slices.Contains(args, "refs/gitsi/mirror/main^{commit}") {
				t.Fatalf("mirror lookup command = %v", args)
			}
			return []byte(second + "\n"), nil
		}
		p := Plan{Revisions: map[string]string{"api": first}}
		if err := e.ResolveVersions(t.Context(), &p); err == nil || !strings.Contains(err.Error(), "mirror branch main changed during selection") {
			t.Fatalf("changed mirror error = %v", err)
		}
	})

	t.Run("hub lookup restricts git transport protocols", func(t *testing.T) {
		e := fixture(t)
		e.Manifest.Mode = "hub"
		e.Manifest.Repositories = map[string]Repository{"api": {Origin: "https://example.invalid/api", Branch: "main"}}
		e.Run = func(_ context.Context, _ string, _ map[string]string, _ io.Reader, args ...string) ([]byte, error) {
			want := gitCommand("-c", "protocol.allow=never", "-c", "protocol.https.allow=always", "-c", "protocol.ssh.allow=always", "ls-remote", "--exit-code", "--", "https://example.invalid/api", "refs/heads/main")
			if !slices.Equal(args, want) {
				t.Fatalf("hub Git command = %v, want %v", args, want)
			}
			return []byte(first + "\trefs/heads/main\n"), nil
		}
		p := Plan{Revisions: map[string]string{"api": ""}}
		if err := e.ResolveVersions(t.Context(), &p); err != nil || p.Revisions["api"] != first {
			t.Fatalf("hub version resolution = %q, %v", p.Revisions["api"], err)
		}
	})

	t.Run("repository needs a source", func(t *testing.T) {
		e := fixture(t)
		e.Manifest.Repositories = map[string]Repository{"api": {Branch: "main"}}
		p := Plan{Revisions: map[string]string{"api": ""}}
		if err := e.ResolveVersions(t.Context(), &p); err == nil || !strings.Contains(err.Error(), "repository needs an origin or local clone") {
			t.Fatalf("missing repository source error = %v", err)
		}
	})

	t.Run("git failures identify unavailable mirror branch", func(t *testing.T) {
		e := fixture(t)
		e.Bridge = t.TempDir()
		e.Manifest.Repositories = map[string]Repository{"api": {Branch: "main"}}
		e.Run = func(context.Context, string, map[string]string, io.Reader, ...string) ([]byte, error) {
			return nil, errors.New("ref missing")
		}
		p := Plan{Revisions: map[string]string{"api": ""}}
		if err := e.ResolveVersions(t.Context(), &p); err == nil || !strings.Contains(err.Error(), "mirrored branch main is unavailable on the hub") {
			t.Fatalf("missing mirror branch error = %v", err)
		}
	})
}
