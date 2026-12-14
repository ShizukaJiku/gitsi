package devstackcmd

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestSelectionAndWorktreeFlagsValidateRepeatableArguments(t *testing.T) {
	var selected selection
	if err := selected.Set(" \t"); err == nil {
		t.Fatal("accepted an empty service selection")
	}
	for _, name := range []string{"api", "backend"} {
		if err := selected.Set(name); err != nil {
			t.Fatal(err)
		}
	}
	if got, want := selected.String(), "api,backend"; got != want {
		t.Fatalf("selection = %q, want %q", got, want)
	}

	worktrees := worktreeFlags{}
	for _, value := range []string{"missing-equals", "=path", "repo="} {
		if err := worktrees.Set(value); err == nil || !strings.Contains(err.Error(), "repository=path") {
			t.Errorf("Set(%q) = %v", value, err)
		}
	}
	if err := worktrees.Set("backend=worktree"); err != nil {
		t.Fatal(err)
	}
	if err := worktrees.Set("backend=another"); err == nil || !strings.Contains(err.Error(), "more than once") {
		t.Fatalf("duplicate worktree returned %v", err)
	}
	want, err := filepath.Abs("worktree")
	if err != nil {
		t.Fatal(err)
	}
	if got := worktrees["backend"]; got != want {
		t.Fatalf("worktree path = %q, want %q", got, want)
	}
}
