package devstack

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBundleRejectsMissingAndInvalidPublicPaths(t *testing.T) {
	t.Run("missing declared file", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "devstack.yml"), []byte("manifest"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(filepath.Join(dir, "assets"), 0o700); err != nil {
			t.Fatal(err)
		}
		manifest := Manifest{Files: []string{"assets/missing.txt"}, Compose: map[string]Group{"back": {Files: []string{"assets/missing.txt"}}}}
		var out bytes.Buffer
		err := Bundle(filepath.Join(dir, "devstack.yml"), manifest, &out)
		if err == nil || !strings.Contains(err.Error(), "project file assets/missing.txt, which the manifest names in compose back, files: ") {
			t.Fatalf("Bundle error = %v, want missing ancestor", err)
		}
	})

	t.Run("ancestor is a file", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "devstack.yml"), []byte("manifest"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "assets"), []byte("file"), 0o600); err != nil {
			t.Fatal(err)
		}
		manifest := Manifest{Files: []string{"assets/logo.txt"}}
		var out bytes.Buffer
		err := Bundle(filepath.Join(dir, "devstack.yml"), manifest, &out)
		if err == nil || !strings.Contains(err.Error(), "ancestors must be regular directories") {
			t.Fatalf("Bundle error = %v, want rejected ancestor file", err)
		}
	})

	t.Run("project file itself is missing", func(t *testing.T) {
		dir := t.TempDir()
		manifest := Manifest{Files: []string{"present.txt"}}
		if err := os.WriteFile(filepath.Join(dir, "present.txt"), []byte("public"), 0o600); err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		err := Bundle(filepath.Join(dir, "missing.yml"), manifest, &out)
		if err == nil || !strings.Contains(err.Error(), "missing.yml") {
			t.Fatalf("Bundle error = %v, want missing manifest", err)
		}
	})
}
