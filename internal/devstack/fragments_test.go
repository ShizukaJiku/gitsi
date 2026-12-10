package devstack

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"io"
	"os"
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
