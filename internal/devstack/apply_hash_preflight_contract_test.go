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

func TestHashInputsRejectsMissingRootAndInput(t *testing.T) {
	if _, err := hashInputs(filepath.Join(t.TempDir(), "missing"), nil); err == nil {
		t.Fatal("hashInputs accepted a missing source root")
	}
	if _, err := hashInputs(t.TempDir(), []string{"missing/**"}); err == nil {
		t.Fatal("hashInputs accepted a missing input path")
	}
}

func TestPreflightStopsAtTheFirstDockerFailure(t *testing.T) {
	for _, failAt := range []int{1, 2} {
		t.Run(map[int]string{1: "docker engine", 2: "docker compose"}[failAt], func(t *testing.T) {
			calls := 0
			e := Engine{Source: t.TempDir(), Run: func(_ context.Context, _ string, _ map[string]string, _ io.Reader, args ...string) ([]byte, error) {
				calls++
				if calls == failAt {
					return nil, errors.New("unavailable")
				}
				return nil, nil
			}}
			err := e.preflight(t.Context(), Plan{Components: []Planned{{Name: "api", Compose: "default"}}})
			if err == nil || !strings.Contains(err.Error(), "unavailable") || calls != failAt {
				t.Fatalf("preflight err=%v calls=%d, want failure at call %d", err, calls, failAt)
			}
		})
	}
}

func TestCheckoutReportsInitFetchAndRevisionFailures(t *testing.T) {
	for _, tc := range []struct {
		name    string
		failAt  int
		output  []byte
		wantErr string
	}{
		{name: "init", failAt: 2, wantErr: "init failed"},
		{name: "fetch", failAt: 3, wantErr: "cannot fetch"},
		{name: "changed revision", failAt: 4, output: []byte("different\n"), wantErr: "changed after confirming"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			e := Engine{
				Source: t.TempDir(), Work: t.TempDir(),
				Manifest: Manifest{Repositories: map[string]Repository{"sample": {Origin: "https://example.invalid/sample", Branch: "main"}}},
				Run: func(_ context.Context, _ string, _ map[string]string, _ io.Reader, args ...string) ([]byte, error) {
					calls++
					if calls == 1 { // the destination is not already at the requested commit
						return nil, errors.New("not initialized")
					}
					if calls == tc.failAt {
						if tc.name == "changed revision" {
							return tc.output, nil
						}
						return nil, errors.New(tc.wantErr)
					}
					if strings.Contains(strings.Join(args, " "), "rev-parse") && strings.Contains(strings.Join(args, " "), "FETCH_HEAD") {
						return []byte("commit\n"), nil
					}
					return nil, nil
				},
			}
			_, err := e.checkout(t.Context(), "sample", "commit")
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("checkout error = %v, want %q", err, tc.wantErr)
			}
		})
	}
}

func TestLoadPrivateRejectsWorkspaceThatIsNotADirectory(t *testing.T) {
	parent := t.TempDir()
	work := filepath.Join(parent, "work")
	if err := os.WriteFile(work, []byte("file"), 0o600); err != nil {
		t.Fatal(err)
	}
	e := fixture(t)
	e.Work = work
	e.Manifest.Environments["local"] = Environment{Private: "private.env"}
	if err := e.LoadPrivate(); err == nil {
		t.Fatal("LoadPrivate accepted a file as the workspace root")
	}
}
