package devstack

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func fragmentDir(t *testing.T, files ...string) string {
	t.Helper()
	dir := t.TempDir()
	for _, f := range append([]string{"devstack.yml"}, files...) {
		path := filepath.Join(dir, filepath.FromSlash(f))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("x-devstack: {}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return filepath.Join(dir, "devstack.yml")
}

func TestFragmentsAreSortedAndOnlyYml(t *testing.T) {
	name := fragmentDir(t, "devstack.d/b.yml", "devstack.d/a/z.yml", "devstack.d/a/notes.txt")
	got, err := Fragments(name)
	if err != nil || !slices.Equal(got, []string{"devstack.d/a/z.yml", "devstack.d/b.yml"}) {
		t.Fatalf("fragments = %v, %v", got, err)
	}
	if got, err := Fragments(fragmentDir(t)); err != nil || got != nil {
		t.Fatalf("no devstack.d must give none: %v, %v", got, err)
	}
}

func TestReadPassesFragmentsToComposeInOrder(t *testing.T) {
	name := fragmentDir(t, "devstack.d/b.yml", "devstack.d/a.yml")
	var args []string
	run := func(_ context.Context, _ string, _ map[string]string, stdin io.Reader, a ...string) ([]byte, error) {
		args = a
		if stdin != nil {
			t.Error("fragments need real paths, not stdin")
		}
		return []byte(`{"x-devstack":{"version":1,"project":"p","mode":"local","components":{"a":{"kind":"infra","group":"g","service":"a"}},` +
			`"compose":{"g":{"files":["c.yml"]}},"environments":{"local":{}}}}`), nil
	}
	if _, err := Read(t.Context(), run, name); err != nil {
		t.Fatal(err)
	}
	want := "-f devstack.yml -f devstack.d/a.yml -f devstack.d/b.yml config --no-interpolate --no-env-resolution --no-path-resolution --format json"
	if !strings.Contains(strings.Join(args, " "), want) {
		t.Fatalf("args = %v", args)
	}
}

func TestBundleIncludesFragmentsAndTheirChangeChangesTheArchive(t *testing.T) {
	name := fragmentDir(t, "devstack.d/a.yml")
	bundle := func() []byte {
		var b bytes.Buffer
		if err := Bundle(name, Manifest{}, &b); err != nil {
			t.Fatal(err)
		}
		return b.Bytes()
	}
	first := bundle()
	z, _ := gzip.NewReader(bytes.NewReader(first))
	var names []string
	for r := tar.NewReader(z); ; {
		h, err := r.Next()
		if err != nil {
			break
		}
		names = append(names, h.Name)
	}
	if !slices.Contains(names, "devstack.d/a.yml") || !slices.Contains(names, "devstack.yml") {
		t.Fatalf("archive holds %v", names)
	}
	if err := os.WriteFile(filepath.Join(filepath.Dir(name), "devstack.d", "a.yml"), []byte("x-devstack: {version: 1}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(first, bundle()) {
		t.Fatal("a changed fragment must change the archive")
	}
}

func TestSourceStateFollowsTheRegisteredFolder(t *testing.T) {
	name := fragmentDir(t, "devstack.d/a.yml")
	dir := filepath.Dir(name)
	asset := filepath.Join(dir, "asset.txt")
	if err := os.WriteFile(asset, []byte("one"), 0o600); err != nil {
		t.Fatal(err)
	}
	work := t.TempDir()
	if s := SourceState(work); s != "unknown" {
		t.Fatalf("nothing registered = %q", s)
	}
	m := Manifest{Files: []string{"asset.txt"}}
	info, err := RegisterProject(work, name, m)
	if err != nil || info.Unchanged {
		t.Fatalf("first registration = %+v, %v", info, err)
	}
	if again, err := RegisterProject(work, name, m); err != nil || !again.Unchanged || again.Digest != info.Digest {
		t.Fatalf("an identical registration must say unchanged: %+v, %v", again, err)
	}
	check := func(want string) {
		t.Helper()
		if got := SourceState(work); got != want {
			t.Fatalf("state = %q, want %q", got, want)
		}
	}
	check("current")
	if err := os.WriteFile(asset, []byte("two"), 0o600); err != nil {
		t.Fatal(err)
	}
	check("stale")
	if err := os.WriteFile(asset, []byte("one"), 0o600); err != nil {
		t.Fatal(err)
	}
	check("current")
	if err := os.WriteFile(filepath.Join(dir, "devstack.d", "b.yml"), []byte("x-devstack: {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	check("stale") // a new fragment is not in the registered archive
	os.Remove(filepath.Join(dir, "devstack.d", "b.yml"))
	os.Remove(asset)
	check("stale") // a registered file vanished
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	check("unknown") // the folder moved: it cannot be compared
}

// With a real Docker Compose, the fragments are merged after the manifest: maps merge, lists append in path order.
func TestReadMergesFragmentsWithRealCompose(t *testing.T) {
	if _, err := exec.LookPath("docker"); err != nil {
		t.Skip("docker is not installed")
	}
	if _, err := Exec(t.Context(), t.TempDir(), nil, nil, "docker", "compose", "version"); err != nil {
		t.Skip("docker compose is not available")
	}
	dir := t.TempDir()
	write := func(name, body string) {
		t.Helper()
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("devstack.yml", `x-devstack:
  version: 1
  project: p
  mode: local
  compose: {g: {files: [compose.yml]}}
  components: {a: {group: g, service: a}}
  environments: {local: {values: [one.env]}}
services:
  a: {image: i, env_file: [missing.env]}
`)
	write("compose.yml", "services: {a: {image: i}}\n")
	write("devstack.d/b.yml", "x-devstack:\n  components: {b: {kind: virtual}}\n  environments: {local: {values: [three.env]}}\n")
	write("devstack.d/a.yml", "x-devstack:\n  environments: {local: {values: [two.env]}}\n")
	m, err := Read(t.Context(), Exec, filepath.Join(dir, "devstack.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := m.Components["b"]; !ok || !slices.Equal(m.Environments["local"].Values, []string{"one.env", "two.env", "three.env"}) {
		t.Fatalf("values = %v", m.Environments["local"].Values)
	}
}
