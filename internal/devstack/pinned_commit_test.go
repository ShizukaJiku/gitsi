package devstack

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A deployment keeps its commit while its mirror moves on, even when the branch was rewritten without it.
func TestAPinnedCommitOutlivesItsBranch(t *testing.T) {
	e := fixture(t)
	e.Run, e.Bridge, e.Manifest.Mode = Exec, t.TempDir(), "hub"
	e.Manifest.Repositories = map[string]Repository{"api": {Origin: "https://example.invalid/api", Branch: "main"}}
	if err := os.MkdirAll(e.Work, 0o700); err != nil {
		t.Fatal(err)
	}
	clone := t.TempDir()
	mirror, ref := e.mirrorLocation("api")
	git := func(args ...string) string {
		t.Helper()
		out, err := Exec(t.Context(), clone, nil, nil, append([]string{"git", "-c", "user.name=t", "-c", "user.email=t@example.invalid"}, args...)...)
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(out))
	}
	commit := func(text string) string {
		t.Helper()
		if err := os.WriteFile(filepath.Join(clone, "file"), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		git("add", "file")
		git("commit", "-qm", text)
		git("push", "-q", "-f", mirror, "HEAD:"+ref)
		return git("rev-parse", "HEAD")
	}
	git("init", "-q", "--bare", mirror)
	git("init", "-q")
	commit("base")
	first := commit("one")
	check := func(when string) {
		t.Helper()
		p := Plan{Revisions: map[string]string{"api": first}}
		if err := e.ResolveVersions(t.Context(), &p); err != nil || p.Revisions["api"] != first {
			t.Fatalf("%s: %v, %v", when, p.Revisions, err)
		}
		if err := os.RemoveAll(filepath.Join(e.Work, "checkouts")); err != nil {
			t.Fatal(err)
		}
		dir, err := e.checkout(t.Context(), "api", first)
		if err != nil {
			t.Fatalf("%s: %v", when, err)
		}
		if text, _ := os.ReadFile(filepath.Join(dir, "file")); string(text) != "one" {
			t.Fatalf("%s: built from %q", when, text)
		}
	}
	check("the tip")
	commit("two")
	check("the branch moved on")
	git("reset", "-q", "--hard", first+"~1")
	tip := commit("rewritten")
	check("the branch was rewritten")

	p := Plan{Revisions: map[string]string{"api": ""}}
	if err := e.ResolveVersions(t.Context(), &p); err != nil || p.Revisions["api"] != tip {
		t.Fatalf("without a commit it is the tip: %v, %v", p.Revisions, err)
	}
	var said string
	e.Progress = func(m string) { said += m }
	e.ReportNewer(t.Context(), State{Applied: &Plan{Revisions: map[string]string{"api": first}}})
	if !strings.Contains(said, "other commits of api") {
		t.Errorf("newer commits: %q", said)
	}
	p.Revisions["api"] = strings.Repeat("a", 40)
	if err := e.ResolveVersions(t.Context(), &p); err == nil || !strings.Contains(err.Error(), "no longer in its mirror") {
		t.Errorf("a commit that is gone: %v", err)
	}
}
