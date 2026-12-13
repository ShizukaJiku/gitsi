package remote

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/layout"
	"github.com/ShizukaJiku/gitsi/internal/module"
)

func TestNativeJobOpsCoverHubValidationAndStoragePaths(t *testing.T) {
	home := t.TempDir()
	cfg := config.Default()
	cfg.Role = config.RoleHub
	cfg.Home = filepath.ToSlash(home)
	env := &module.Env{Config: cfg}
	ops := module.IndexHubOps(jobOps())
	call := func(name string, value any) (any, error) {
		t.Helper()
		var raw json.RawMessage
		if value != nil {
			data, err := json.Marshal(value)
			if err != nil {
				t.Fatal(err)
			}
			raw = data
		}
		return ops[name].Run(context.Background(), env, raw, nil)
	}

	// A missing jobs directory is the normal initial state and lists as empty.
	got, err := call("jobs.list", nil)
	if jobs, ok := got.([]Job); err != nil || !ok || len(jobs) != 0 {
		t.Fatalf("empty jobs list = %#v, %v", got, err)
	}

	if _, err := call("jobs.logs", "not-json"); err == nil {
		t.Fatal("malformed logs arguments were accepted")
	}
	if _, err := call("jobs.stop", nil); err == nil {
		t.Fatal("missing stop arguments were accepted")
	}
	if _, err := call("jobs.start", startArgs{ID: "bad", Command: "echo ok"}); err == nil {
		t.Fatal("invalid job id was accepted by the hub")
	}
	if _, err := call("jobs.start", startArgs{ID: "deadbeef", Command: "  "}); err == nil {
		t.Fatal("empty command was accepted by the hub")
	}

	dir := filepath.FromSlash(layout.ForHub(cfg, home).Jobs)
	jobDir := filepath.Join(dir, "deadbeef")
	if err := os.MkdirAll(jobDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(jobDir, "meta.json"), []byte(`{"exe":"echo","cwd":"C:/work","started":"2026-01-01T00:00:00Z"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(jobDir, "out.log"), []byte("hello from job\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err = call("jobs.list", nil)
	if jobs, ok := got.([]Job); err != nil || !ok || len(jobs) != 1 || jobs[0].ID != "deadbeef" || jobs[0].State != "lost" {
		t.Fatalf("stored jobs list = %#v, %v", got, err)
	}
	got, err = call("jobs.logs", logsArgs{ID: "deadbeef", Offset: -6})
	if chunk, ok := got.(logChunk); err != nil || !ok || chunk.NoJob || string(chunk.Data) != "m job\n" || chunk.Offset != 15 {
		t.Fatalf("stored job logs = %#v, %v", got, err)
	}
	got, err = call("jobs.stop", jobArgs{ID: "deadbeef"})
	if result, ok := got.(stopResult); err != nil || !ok || result.Outcome != "not-running" {
		t.Fatalf("stored job stop = %#v, %v", got, err)
	}
	got, err = call("jobs.start", startArgs{ID: "deadbeef", Command: "echo again"})
	if result, ok := got.(startResult); err != nil || !ok || !result.Existing {
		t.Fatalf("idempotent job start = %#v, %v", got, err)
	}
}
