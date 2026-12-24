package cleanup

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/fsx"
)

func put(t *testing.T, path, data string, age time.Duration) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	when := time.Now().Add(-age)
	if err := os.Chtimes(path, when, when); err != nil {
		t.Fatal(err)
	}
}

func gone(path string) bool { _, err := os.Stat(path); return os.IsNotExist(err) }

// A job cut off by a reboot has no exit file and nothing runs it: it goes like a finished one. A running one stays.
func TestJobsRemovesLostOnes(t *testing.T) {
	dir := t.TempDir()
	old := JobsMaxAge + time.Hour
	for name, age := range map[string]time.Duration{"lost": old, "running": old, "recent": time.Hour} {
		put(t, filepath.Join(dir, name, "meta.json"), "{}", age)
		put(t, filepath.Join(dir, name, "out.log"), "x", age)
	}
	put(t, filepath.Join(dir, "legacy", "out.log"), "x", old) // no meta.json: whether it runs cannot be told
	release, err := fsx.Lock(filepath.Join(dir, "running", "running"), 0)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	removed := Jobs(dir, time.Now(), false)
	if len(removed) != 1 || removed[0].Name != "lost" || !gone(filepath.Join(dir, "lost")) ||
		gone(filepath.Join(dir, "running")) || gone(filepath.Join(dir, "recent")) || gone(filepath.Join(dir, "legacy")) {
		t.Fatalf("%+v", removed)
	}
}

// A run -repo clone nobody used for a long time goes; one recently used, locked by a run or with a running job stays.
func TestWorkRemovesUnusedClones(t *testing.T) {
	home := t.TempDir()
	work, jobs := filepath.Join(home, "work"), filepath.Join(home, "jobs")
	old := WorkMaxAge + time.Hour
	for _, name := range []string{"unused", "used", "locked", "busy"} {
		put(t, filepath.Join(work, name, ".git", "index"), "x", old)
		put(t, filepath.Join(work, name, "bin", "out"), "x", old)
	}
	if err := os.Chmod(filepath.Join(work, "unused", "bin", "out"), 0o400); err != nil { // as git's objects
		t.Fatal(err)
	}
	put(t, filepath.Join(work, "used.run-lock"), "", time.Hour)
	release, err := fsx.Lock(filepath.Join(work, "locked.run-lock"), 0)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	when := time.Now().Add(-old)
	if err := os.Chtimes(filepath.Join(work, "locked.run-lock"), when, when); err != nil {
		t.Fatal(err)
	}
	put(t, filepath.Join(jobs, "j1", "meta.json"), `{"cwd":"`+filepath.ToSlash(filepath.Join(work, "busy", "backend"))+`"}`, old)
	running, err := fsx.Lock(filepath.Join(jobs, "j1", "running"), 0)
	if err != nil {
		t.Fatal(err)
	}
	defer running()
	put(t, filepath.Join(work, goneClone+"1-half", "in.dll"), "x", 0)
	removed := Work(work, jobs, time.Now(), false)
	if len(removed) != 1 || removed[0].Name != "unused" || !gone(filepath.Join(work, "unused")) ||
		gone(filepath.Join(work, "used")) || gone(filepath.Join(work, "locked")) || !gone(filepath.Join(work, goneClone+"1-half")) || gone(filepath.Join(work, "busy")) {
		t.Fatalf("%+v", removed)
	}
}
