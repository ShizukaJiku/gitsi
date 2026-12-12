package devstack

import (
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"
)

// A service that does not become healthy reports why: the end of its log is in the error and in the saved state, taken before
// the rollback replaces the container.
func TestFailedServiceReportsItsLogs(t *testing.T) {
	e := fixture(t)
	run := e.Run
	e.Run = func(ctx context.Context, dir string, env map[string]string, in io.Reader, args ...string) ([]byte, error) {
		switch {
		case slices.Contains(args, "--wait"):
			return nil, errors.New("container is unhealthy")
		case slices.Contains(args, "logs"):
			return []byte("starting\nnginx: [emerg] cannot load certificate \"/etc/nginx/tls/localhost.crt\"\n"), nil
		}
		return run(ctx, dir, env, in, args...)
	}
	_, err := e.Apply(t.Context(), []string{"api"}, false)
	if err == nil || !strings.Contains(err.Error(), "last log lines of db") || !strings.Contains(err.Error(), "cannot load certificate") {
		t.Fatalf("the error does not carry the service's log: %v", err)
	}
	if s, _ := e.Status(); !strings.Contains(s.Failure, "cannot load certificate") {
		t.Fatalf("the saved failure does not carry the service's log: %q", s.Failure)
	}
}

// With no log to read, the message is the one it was.
func TestFailedServiceWithoutLogsKeepsItsMessage(t *testing.T) {
	e := fixture(t)
	run := e.Run
	e.Run = func(ctx context.Context, dir string, env map[string]string, in io.Reader, args ...string) ([]byte, error) {
		switch {
		case slices.Contains(args, "--wait"):
			return nil, errors.New("container is unhealthy")
		case slices.Contains(args, "logs"):
			return nil, errors.New("no such container")
		}
		return run(ctx, dir, env, in, args...)
	}
	_, err := e.Apply(t.Context(), []string{"api"}, false)
	if err == nil || strings.Contains(err.Error(), "last log lines") || !strings.Contains(err.Error(), "container is unhealthy") {
		t.Fatalf("unexpected error: %v", err)
	}
}
