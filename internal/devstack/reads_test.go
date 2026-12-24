package devstack

import (
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"
)

func TestReadsNamesTheVariablesNobodyDeclared(t *testing.T) {
	e := fixture(t)
	e.Bridge = "/bridge"
	e.Manifest.Repositories = map[string]Repository{"orders": {Branch: "main"}}
	e.Manifest.Components = map[string]Component{"api": {Group: "sample", Service: "api", Repo: "orders", Reads: []string{"src/application.yml", "gone.yml"}}}
	asked := ""
	e.Run = func(_ context.Context, _ string, _ map[string]string, _ io.Reader, args ...string) ([]byte, error) {
		asked = args[len(args)-1]
		if strings.HasSuffix(asked, ":gone.yml") {
			return nil, errors.New("path 'gone.yml' does not exist")
		}
		return []byte("key: ${CIPHER_KEY}\niv: ${CIPHER_IV}${CIPHER_KEY}\n  # old: ${COMMENTED}\nport: ${PORT:8080}\nurl: ${GIVEN}/${app.path}\nempty: ${UNSET}\n"), nil
	}
	p := Plan{Components: []Planned{{Name: "api", Compose: "sample/api", Repo: "orders"}},
		effectiveGroups: map[string]effectiveGroup{"sample": e.readEffectiveGroup([]byte(`{"services":{"api":{"environment":{"GIVEN":"","UNSET":null}}}}`))}}
	got := e.undeclaredReads(t.Context(), p)
	if len(got) != 2 || !strings.Contains(got[0], "does not receive: CIPHER_IV, CIPHER_KEY, UNSET;") || !strings.Contains(got[1], "gone.yml, named in reads, could not be read") {
		t.Fatalf("%q", got)
	}
	if asked != "refs/gitsi/mirror/main:gone.yml" {
		t.Fatalf("read from %q", asked)
	}
	p.Revisions = map[string]string{"orders": "abc"}
	if e.undeclaredReads(t.Context(), p); asked != "abc:gone.yml" {
		t.Fatalf("read from %q", asked)
	}
	for _, bad := range []Component{{Group: "sample", Service: "api", Reads: []string{"a.yml"}}, {Group: "sample", Service: "api", Repo: "orders", Reads: []string{"../a.yml"}}} {
		if err := validateReads("api", bad); err == nil {
			t.Fatalf("accepted %+v", bad)
		}
	}
	if !slices.Equal(e.undeclaredReads(t.Context(), Plan{}), nil) {
		t.Fatal("an empty plan warned")
	}
}
