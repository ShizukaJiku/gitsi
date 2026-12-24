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
		if slices.Contains(args, "inspect") {
			return []byte(`["APP_HOME=/app"]`), nil
		}
		asked = args[len(args)-1]
		if strings.HasSuffix(asked, ":gone.yml") {
			return nil, errors.New("path 'gone.yml' does not exist")
		}
		return []byte("key: ${CIPHER_KEY}\niv: ${CIPHER_IV}${CIPHER_KEY}\n  # old: ${COMMENTED}\nport: ${PORT:8080}\nurl: ${GIVEN}/${app.path}\nempty: ${UNSET}\nhome: ${APP_HOME}/${HOSTNAME}\ndb: ${GIVEN:${LEGACY}} ${OTHER:x${FALLBACK}}\n"), nil
	}
	p := Plan{Components: []Planned{{Name: "api", Compose: "sample/api", Repo: "orders", Image: "orders:1"}},
		effectiveGroups: map[string]effectiveGroup{"sample": e.readEffectiveGroup([]byte(`{"services":{"api":{"environment":{"GIVEN":"","UNSET":null}}}}`))}}
	got := e.undeclaredReads(t.Context(), p)
	if len(got) != 2 || !strings.Contains(got[0], "does not receive: CIPHER_IV, CIPHER_KEY, FALLBACK, UNSET;") || !strings.Contains(got[1], "gone.yml, named in reads, could not be read") {
		t.Fatalf("%q", got)
	}
	if asked != "refs/gitsi/mirror/main:gone.yml" {
		t.Fatalf("read from %q", asked)
	}
	p.Revisions = map[string]string{"orders": "abc"}
	var refs []string
	run := e.Run
	e.Run = func(ctx context.Context, dir string, env map[string]string, in io.Reader, args ...string) ([]byte, error) {
		if last := args[len(args)-1]; strings.HasPrefix(last, "abc:") {
			refs = append(refs, last)
			return nil, errors.New("bad object abc")
		}
		return run(ctx, dir, env, in, args...)
	}
	if got := e.undeclaredReads(t.Context(), p); len(refs) != 2 || len(got) != 2 || !strings.Contains(got[0], "CIPHER_IV") {
		t.Fatalf("a commit the mirror lacks is read at the branch: %v %q", refs, got)
	}
	p.Services = map[string]ServiceVersion{"api": {Commit: "abc", Hold: true, Worktree: &WorktreeVersion{Dirty: true}}}
	if got := e.undeclaredReads(t.Context(), p); got != nil {
		t.Fatalf("a debugged copy is not in any commit: %q", got)
	}
	e.Manifest.Mode = "local"
	for _, bad := range []Component{{Group: "sample", Service: "api", Reads: []string{"a.yml"}}, {Group: "sample", Service: "api", Repo: "orders", Reads: []string{"../a.yml"}},
		{Group: "sample", Service: "api", Repo: "orders", Reads: []string{"a.yml"}}} {
		if err := e.Manifest.validateReads("api", bad); err == nil {
			t.Fatalf("accepted %+v", bad)
		}
	}
	if !slices.Equal(e.undeclaredReads(t.Context(), Plan{}), nil) {
		t.Fatal("an empty plan warned")
	}
}
