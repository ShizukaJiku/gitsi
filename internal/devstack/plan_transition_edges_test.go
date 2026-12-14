package devstack

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSaveEffectiveSkipsPlansWithoutComposeOrRouting(t *testing.T) {
	e := fixture(t)
	if got, err := e.saveEffective(t.Context(), nil, "", e); err != nil || got != "" {
		t.Fatalf("nil plan effective snapshot = %q, %v", got, err)
	}
	empty := Plan{}
	if got, err := e.saveEffective(t.Context(), &empty, "", e); err != nil || got != "" {
		t.Fatalf("empty plan effective snapshot = %q, %v", got, err)
	}
}

func TestSaveEffectiveRemovesTemporarySnapshotWhenComposeFails(t *testing.T) {
	e := fixture(t)
	if err := os.MkdirAll(e.Work, 0o700); err != nil {
		t.Fatal(err)
	}
	e.Run = func(context.Context, string, map[string]string, io.Reader, ...string) ([]byte, error) {
		return nil, errors.New("compose config failed")
	}
	p := Plan{Components: []Planned{{Name: "api", Kind: "service", Compose: "sample/api"}}}
	if _, err := e.saveEffective(t.Context(), &p, "", e); err == nil || !strings.Contains(err.Error(), "cannot save effective Compose configuration") {
		t.Fatalf("saveEffective compose failure = %v", err)
	}
	entries, err := os.ReadDir(e.Work)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), "effective-") {
			t.Fatalf("failed snapshot was not cleaned up: %s", entry.Name())
		}
	}
}

func TestResolveVersionsRejectsInvalidAndUnselectedOverrides(t *testing.T) {
	t.Run("malformed commit", func(t *testing.T) {
		e := fixture(t)
		e.Manifest.Repositories = map[string]Repository{"api": {Origin: "https://example.invalid/api", Branch: "main"}}
		p := Plan{Revisions: map[string]string{"api": "not-a-commit"}}
		if err := e.ResolveVersions(t.Context(), &p); err == nil || !strings.Contains(err.Error(), "api: invalid commit") {
			t.Fatalf("invalid commit revision = %v", err)
		}
	})
	t.Run("override outside selection", func(t *testing.T) {
		e := fixture(t)
		e.Worktrees = map[string]string{"unused": t.TempDir()}
		p := Plan{Revisions: map[string]string{}}
		if err := e.ResolveVersions(t.Context(), &p); err == nil || !strings.Contains(err.Error(), "worktree override needs a repository") {
			t.Fatalf("unselected override = %v", err)
		}
	})
}

func TestRecoverWithoutJournalLeavesWorkspaceUnchanged(t *testing.T) {
	e := fixture(t)
	if err := e.Recover(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(e.Work, "state.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("empty recovery created state: %v", err)
	}
}
