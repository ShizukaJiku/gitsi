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

func TestFailureShowsCauseInjectedNamesAndSavesTheLog(t *testing.T) {
	e := fixture(t)
	e.Manifest.FailurePatterns = []string{"Caused by:"}
	e.Manifest.Environments["local"] = Environment{Targets: map[string]Target{
		"cache": {Bindings: map[string]Binding{"db": {Env: map[string]string{"CACHE_HOST": "secret-host"}}}}}}
	run := e.Run
	e.Run = func(ctx context.Context, dir string, env map[string]string, in io.Reader, args ...string) ([]byte, error) {
		switch {
		case slices.Contains(args, "--wait"):
			return nil, errors.New("container is unhealthy")
		case slices.Contains(args, "logs"):
			return []byte("boot\nCaused by: no such class BlobClient\n\tat a.b.C(C.java:1)\nhint: add the module\n" +
				strings.Repeat("WARN exporter retry\n", 40)), nil
		}
		return run(ctx, dir, env, in, args...)
	}
	_, err := e.Apply(t.Context(), []string{"api"}, false)
	if err == nil {
		t.Fatal("expected a failure")
	}
	for _, want := range []string{"why db failed", "Caused by: no such class BlobClient\nhint: add the module", "injected by cache (remote): CACHE_HOST", "full log: "} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error lacks %q: %v", want, err)
		}
	}
	if strings.Contains(err.Error(), "secret-host") || strings.Contains(err.Error(), "C.java") {
		t.Errorf("error carries a value or a stack frame: %v", err)
	}
	saved, readErr := os.ReadFile(filepath.Join(e.Work, "logs", "db.log"))
	if readErr != nil || !strings.HasPrefix(string(saved), "boot\n") || !strings.Contains(string(saved), "C.java") {
		t.Fatalf("saved log = %q, %v", saved, readErr)
	}
}
