package devstack

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestDoctorSplitsJoinedErrorsAndNamesTheKey(t *testing.T) {
	err := errors.Join(fmt.Errorf("api: required variable PW is missing (sources: a)"), errors.Join(errors.New("Docker engine is unavailable"), errors.New("x")))
	parts := flatten(err)
	if len(parts) != 3 {
		t.Fatalf("flatten = %v", parts)
	}
	if f := blocking("hub", parts[0]); f.Key != "PW" || f.Level != "blocking" || f.Side != "hub" {
		t.Fatalf("finding = %+v", f)
	}
	if f := blocking("hub", errors.New("soap-core: EBANK_DEV_SOAP_TLS_NAME must contain a TLS hostname")); f.Key != "EBANK_DEV_SOAP_TLS_NAME" {
		t.Fatalf("fallback key = %+v", f)
	}
	if f := blocking("hub", errors.New("docker: COMPOSE_PROJECT_NAME is set twice")); f.Key != "" {
		t.Fatalf("a variable Docker mentions is not a key to set: %+v", f)
	}
	if f := blocking("hub", parts[1]); f.Key != "" {
		t.Fatalf("no key expected: %+v", f)
	}
	if Blocks([]Finding{{Level: "warning"}}) || !Blocks([]Finding{{Level: "warning"}, {Level: "blocking"}}) {
		t.Fatal("only blocking findings block")
	}
}

func TestMissingBindSourcesReportsOnlyAbsentAbsolutePaths(t *testing.T) {
	dir := t.TempDir()
	present := filepath.Join(dir, "present")
	absent := filepath.Join(dir, "redis-ca.pem")
	if err := os.WriteFile(present, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	model := fmt.Sprintf(`{"services":{"s":{"volumes":[{"type":"bind","source":%q},{"type":"bind","source":%q},{"type":"bind","source":%q},{"type":"volume","source":"data"},{"type":"bind","source":"relative"}]}}}`,
		filepath.ToSlash(present), filepath.ToSlash(absent), filepath.ToSlash(absent))
	if got := missingBindSources([]byte(model), "s"); !slices.Equal(got, []string{filepath.ToSlash(absent)}) {
		t.Fatalf("missing = %v", got)
	}
	if got := missingBindSources([]byte("not json"), "s"); got != nil {
		t.Fatalf("a model it cannot read reports nothing: %v", got)
	}
}
