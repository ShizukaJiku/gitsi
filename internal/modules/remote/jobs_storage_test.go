package remote

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/fsx"
)

func TestNativeJobStorageSkipsInvalidRecordsAndReportsMissingExit(t *testing.T) {
	root := t.TempDir()
	write := func(path, data string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, path), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{"12345678", "aaaaaaaa", "bbbbbbbb", "unrelated"} {
		if err := os.Mkdir(filepath.Join(root, id), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	write("12345678/meta.json", `{"id":"ignored"}`)
	write("12345678/exit", "7")
	write("12345678/out.log", "first\nlast\n")
	write("aaaaaaaa/meta.json", `{}`)
	write("bbbbbbbb/meta.json", `{`)
	write("unrelated/meta.json", `{}`)
	write("cccccccc", "ordinary file")

	jobs, err := nativeList(root)
	if err != nil || len(jobs) != 2 {
		t.Fatalf("jobs %+v, error %v", jobs, err)
	}
	states := map[string]string{}
	for _, job := range jobs {
		states[job.ID] = job.State
	}
	if states["12345678"] != "exited" || states["aaaaaaaa"] != "lost" {
		t.Fatalf("unexpected job states %v", states)
	}
	for _, tc := range []struct {
		offset int64
		want   string
	}{
		{-5, "last\n"},
		{-40, "first\nlast\n"},
		{200, ""},
	} {
		chunk, err := nativeLogs(filepath.Join(root, "12345678"), tc.offset)
		if err != nil || chunk.NoJob || chunk.State != "exited" || chunk.Exit != "7" ||
			chunk.Offset != 11 || !slices.Equal(chunk.Data, []byte(tc.want)) {
			t.Fatalf("offset %d: got %+v, error %v", tc.offset, chunk, err)
		}
	}
	missing := filepath.Join(root, "deadbeef")
	if chunk, err := nativeLogs(missing, 0); err != nil || !chunk.NoJob {
		t.Fatalf("missing log returned %+v, %v", chunk, err)
	}
	if stop, err := nativeStop(t.Context(), missing); err != nil || stop.Outcome != "no-job" {
		t.Fatalf("missing job stop returned %+v, %v", stop, err)
	}
	if stop, err := nativeStop(t.Context(), filepath.Join(root, "aaaaaaaa")); err != nil || stop.Outcome != "not-running" {
		t.Fatalf("lost job stop returned %+v, %v", stop, err)
	}
	if _, err := nativeJob(filepath.Join(root, "bbbbbbbb")); err == nil {
		t.Fatal("malformed job metadata was accepted")
	}
}

func TestNativeStopSignalsSupervisorAndHonorsCancellation(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "meta.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	release, err := fsx.Lock(filepath.Join(dir, "running"), 0)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	marker := filepath.Join(dir, "stop")
	if err := os.Mkdir(marker, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := nativeStop(t.Context(), dir); err == nil {
		t.Fatal("stop reported success with a blocked stop marker")
	}
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := nativeStop(ctx, dir); !errors.Is(err, context.Canceled) {
		t.Fatalf("stop returned %v, expected cancellation", err)
	}
	info, err := os.Stat(marker)
	if err != nil || !info.Mode().IsRegular() {
		t.Fatalf("supervisor did not receive the stop request: %v", err)
	}
}
