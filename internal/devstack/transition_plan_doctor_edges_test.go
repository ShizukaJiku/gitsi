package devstack

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestRecoverReturnsLockAndStateReadErrors(t *testing.T) {
	t.Run("lock failure", func(t *testing.T) {
		parent := t.TempDir()
		blocked := filepath.Join(parent, "file")
		if err := os.WriteFile(blocked, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		e := fixture(t)
		e.Work = filepath.Join(blocked, "work")
		if err := e.Recover(t.Context()); err == nil {
			t.Fatal("Recover ignored an unavailable workspace lock")
		}
	})
	t.Run("state read failure", func(t *testing.T) {
		e := fixture(t)
		if err := os.MkdirAll(e.Work, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(filepath.Join(e.Work, "state.json"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := e.Recover(t.Context()); err == nil {
			t.Fatal("Recover ignored an unreadable state path")
		}
	})
}

func TestRecordStoppedContainersSortsDeletesAndReportsFailure(t *testing.T) {
	e := fixture(t)
	s := State{stopped: map[string][]string{"example-api": {"stale"}}}
	e.Run = func(context.Context, string, map[string]string, io.Reader, ...string) ([]byte, error) {
		return []byte("z-container\na-container\nm-container\n"), nil
	}
	if err := e.recordStoppedContainers(t.Context(), "example/api", &s); err != nil {
		t.Fatal(err)
	}
	if got, want := s.stopped["example/api"], []string{"a-container", "m-container", "z-container"}; !slices.Equal(got, want) {
		t.Fatalf("recorded containers = %v, want %v", got, want)
	}
	e.Run = func(context.Context, string, map[string]string, io.Reader, ...string) ([]byte, error) {
		return nil, nil
	}
	if err := e.recordStoppedContainers(t.Context(), "example/api", &s); err != nil {
		t.Fatal(err)
	}
	if _, exists := s.stopped["example/api"]; exists {
		t.Fatalf("empty query kept stale container record: %v", s.stopped)
	}
	e.Run = func(context.Context, string, map[string]string, io.Reader, ...string) ([]byte, error) {
		return nil, errors.New("docker unavailable")
	}
	if err := e.recordStoppedContainers(t.Context(), "example/api", &s); err == nil || err.Error() != "cannot record stopped containers" {
		t.Fatalf("query failure = %v", err)
	}
}

func TestPlanReportFlattensJoinedDiagnostics(t *testing.T) {
	p := Plan{}
	p.Report(nil)
	p.Report(errors.Join(errors.New("first"), errors.Join(errors.New("second"), errors.New("third"))))
	if want := []string{"first", "second", "third"}; !slices.Equal(p.Errors, want) {
		t.Fatalf("plan errors = %v, want %v", p.Errors, want)
	}
}

func TestUnderPathRequiresAPathBoundary(t *testing.T) {
	for _, tc := range []struct {
		target, file, want string
		ok                 bool
	}{
		{target: "/trust/", file: "/trust", want: "", ok: true},
		{target: "/trust", file: "/trust/cert.jks", want: "cert.jks", ok: true},
		{target: "/trust", file: "/truststore/cert.jks", ok: false},
		{target: "/trust", file: "/opt/cert.jks", ok: false},
	} {
		got, ok := underPath(tc.target, tc.file)
		if got != tc.want || ok != tc.ok {
			t.Errorf("underPath(%q, %q) = %q, %v; want %q, %v", tc.target, tc.file, got, ok, tc.want, tc.ok)
		}
	}
}
