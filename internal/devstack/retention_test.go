package devstack

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRetentionKeepsAppliedPreviousAndMounted(t *testing.T) {
	work := t.TempDir()
	exists := func(path string) bool {
		_, err := os.Stat(filepath.Join(work, path))
		return err == nil
	}
	put := func(path string, age time.Duration) {
		full := filepath.Join(work, path)
		if err := os.MkdirAll(full, 0o700); err != nil {
			t.Fatal(err)
		}
		at := time.Now().Add(-age)
		if err := os.Chtimes(full, at, at); err != nil {
			t.Fatal(err)
		}
	}
	digest := func(c string) string { return strings.Repeat(c, 64) }
	commit := func(c string) string { return strings.Repeat(c, 40) }
	mounted, stale, previous, current := digest("a"), digest("b"), digest("c"), digest("d")
	for i, d := range []string{mounted, stale, previous, current} {
		put("registry/snapshots/"+d, time.Duration(4-i)*time.Hour)
		if err := os.WriteFile(filepath.Join(work, "registry", d+".tar.gz"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []string{"1", "2", "3"} {
		put("checkouts/api/"+commit(c), 0)
	}
	s := State{
		Applied:  &Plan{Components: []Planned{{Name: "api", Repo: "api"}}, Revisions: map[string]string{"api": commit("3")}},
		previous: map[string]previousDeployment{"api": {Version: ServiceVersion{Commit: commit("2")}}},
	}
	dockerDown := true
	e := Engine{Work: work, Run: func(_ context.Context, _ string, _ map[string]string, _ io.Reader, args ...string) ([]byte, error) {
		if dockerDown {
			return nil, errors.New("docker is down")
		}
		if args[1] == "ps" {
			return []byte("container1\n"), nil
		}
		return []byte(`[{"Source":"C:\\work\\registry\\snapshots\\` + mounted + `\\platform"}]`), nil
	}}

	e.prune(t.Context(), s)
	if !exists("registry/snapshots/" + stale) {
		t.Fatal("without knowing what containers mount, no snapshot may be removed")
	}
	if exists("checkouts/api/"+commit("1")) || !exists("checkouts/api/"+commit("2")) || !exists("checkouts/api/"+commit("3")) {
		t.Fatal("checkouts must keep the applied and previous commits only")
	}
	dockerDown = false
	e.prune(t.Context(), s)
	if exists("registry/snapshots/"+stale) || exists("registry/"+stale+".tar.gz") {
		t.Fatal("an unreferenced old snapshot and its archive must be removed")
	}
	for _, d := range []string{mounted, previous, current} {
		if !exists("registry/snapshots/"+d) || !exists("registry/"+d+".tar.gz") {
			t.Fatalf("snapshot %s... is still needed", d[:4])
		}
	}
}
