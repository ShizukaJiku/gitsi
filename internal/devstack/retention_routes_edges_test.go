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
	"time"
)

func addTimedSnapshots(t *testing.T, dir string, ids []string) {
	t.Helper()
	root := filepath.Join(dir, "snapshots")
	for i, id := range ids {
		snapshot := filepath.Join(root, id)
		if err := os.MkdirAll(snapshot, 0o700); err != nil {
			t.Fatal(err)
		}
		stamp := time.Unix(int64(i+1), 0)
		if err := os.Chtimes(snapshot, stamp, stamp); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, id+".tar.gz"), []byte(id), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(root, "not-a-digest"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "readme"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestOldSnapshotsKeepsNewestTwoAndIgnoresOtherEntries(t *testing.T) {
	dir := t.TempDir()
	ids := []string{strings.Repeat("a", 64), strings.Repeat("b", 64), strings.Repeat("c", 64), strings.Repeat("d", 64)}
	addTimedSnapshots(t, dir, ids)
	if got, want := oldSnapshots(dir), []string{ids[1], ids[0]}; !slices.Equal(got, want) {
		t.Fatalf("old snapshots = %v, want %v", got, want)
	}
}

func TestPruneSnapshotsDeletesUnusedButKeepsReferencedOldRevision(t *testing.T) {
	e := fixture(t)
	ids := []string{strings.Repeat("a", 64), strings.Repeat("b", 64), strings.Repeat("c", 64), strings.Repeat("d", 64)}
	addTimedSnapshots(t, e.Work, ids)
	if err := os.MkdirAll(filepath.Join(e.Work, "effective-current"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(e.Work, "effective-current", "model.json"), []byte(ids[1]), 0o600); err != nil {
		t.Fatal(err)
	}
	e.Run = func(_ context.Context, _ string, _ map[string]string, _ io.Reader, args ...string) ([]byte, error) {
		if slices.Contains(args, "ps") {
			return nil, nil
		}
		t.Fatalf("unexpected retention command: %v", args)
		return nil, nil
	}
	e.pruneSnapshots(t.Context())
	for i, id := range ids {
		_, statErr := os.Stat(filepath.Join(e.Work, "snapshots", id))
		keep := i >= 2 || i == 1
		if keep && statErr != nil {
			t.Errorf("kept snapshot %s was removed: %v", id, statErr)
		}
		if !keep && !errors.Is(statErr, os.ErrNotExist) {
			t.Errorf("unused snapshot %s remains: %v", id, statErr)
		}
	}
	if _, err := os.Stat(filepath.Join(e.Work, ids[0]+".tar.gz")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("unused archive remains: %v", err)
	}
}

func TestPruneSnapshotsLeavesDataWhenDockerInspectionFails(t *testing.T) {
	e := fixture(t)
	ids := []string{strings.Repeat("a", 64), strings.Repeat("b", 64), strings.Repeat("c", 64)}
	addTimedSnapshots(t, e.Work, ids)
	e.Run = func(_ context.Context, _ string, _ map[string]string, _ io.Reader, args ...string) ([]byte, error) {
		if slices.Contains(args, "ps") {
			return []byte("container-id"), nil
		}
		return nil, errors.New("docker inspect unavailable")
	}
	e.pruneSnapshots(t.Context())
	if _, err := os.Stat(filepath.Join(e.Work, "snapshots", ids[0])); err != nil {
		t.Fatalf("snapshot was removed without a complete reference scan: %v", err)
	}
}

func TestRemoveSnapshotRemovesDirectoryAndArchive(t *testing.T) {
	dir := t.TempDir()
	id := strings.Repeat("f", 64)
	addTimedSnapshots(t, dir, []string{id})
	removeSnapshot(dir, id)
	for _, path := range []string{filepath.Join(dir, "snapshots", id), filepath.Join(dir, id+".tar.gz")} {
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s remains after removal: %v", path, err)
		}
	}
}
