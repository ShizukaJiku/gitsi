package devstack

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCheckRecordsPrivateConfigurationFailure(t *testing.T) {
	e := fixture(t)
	e.Manifest.Environments["local"] = Environment{Private: "private.json"}
	if err := os.MkdirAll(e.Work, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(e.Work, "private.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := e.Check(t.Context(), []string{"api"})
	if err == nil || !strings.Contains(err.Error(), "private values file private.json") {
		t.Fatalf("Check error = %v", err)
	}
	s, statusErr := e.Status()
	if statusErr != nil || s.Stage != "validate" || !strings.Contains(s.Failure, "private values file private.json") {
		t.Fatalf("Check did not record validation failure: state=%+v error=%v", s, statusErr)
	}
}

func TestCheckRecordsResolveFailureAndReportsStateReadFailure(t *testing.T) {
	t.Run("resolve", func(t *testing.T) {
		e := fixture(t)
		err := e.Check(t.Context(), []string{"missing"})
		if err == nil || !strings.Contains(err.Error(), "unknown component") {
			t.Fatalf("Check error = %v", err)
		}
		s, statusErr := e.Status()
		if statusErr != nil || s.Stage != "validate" || !strings.Contains(s.Failure, "unknown component") {
			t.Fatalf("Check did not record resolve failure: state=%+v error=%v", s, statusErr)
		}
	})

	t.Run("corrupt state", func(t *testing.T) {
		e := fixture(t)
		if err := os.MkdirAll(e.Work, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(e.Work, "state.json"), []byte("{"), 0o600); err != nil {
			t.Fatal(err)
		}
		err := e.Check(t.Context(), nil)
		if err == nil || !strings.Contains(err.Error(), "read project state") {
			t.Fatalf("Check error = %v", err)
		}
	})
}

func TestCheckJoinsLockFailureAfterInputFailure(t *testing.T) {
	e := fixture(t)
	e.Work = filepath.Join(t.TempDir(), "workspace-file")
	if err := os.WriteFile(e.Work, []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := e.Check(t.Context(), []string{"missing"})
	if err == nil || !strings.Contains(err.Error(), "unknown component") || !strings.Contains(err.Error(), "\n") {
		t.Fatalf("Check error should preserve the input and lock failures: %v", err)
	}
}
