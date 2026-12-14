package devstack

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestProcessTraceReportsCommandsAndElapsedTime(t *testing.T) {
	path := filepath.Join(t.TempDir(), "processes.log")
	var reports []string
	trace := &processTrace{path: path, report: func(message string) { reports = append(reports, message) }}
	trace.setStage("checking")
	_, err := trace.run(func(_ context.Context, _ string, _ map[string]string, _ io.Reader, _ ...string) ([]byte, error) {
		return nil, nil
	}, t.Context(), t.TempDir(), map[string]string{"GITSI_DEVSTACK_COMPONENT": "api"}, nil, "docker", "compose", "version")
	if err != nil {
		t.Fatal(err)
	}
	log, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"stage=\"checking\"", "process=\"docker compose\"", "component=\"api\"", "duration=", "active=0"} {
		if !strings.Contains(string(log), want) {
			t.Errorf("process log missing %q: %s", want, log)
		}
	}
	if len(reports) != 2 || !strings.Contains(reports[0], "Process start") || !strings.Contains(reports[1], "Process finish") {
		t.Fatalf("live reports = %v", reports)
	}
}
