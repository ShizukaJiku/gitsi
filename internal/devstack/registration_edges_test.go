package devstack

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/archive"
)

func TestProjectLookupRejectsInvalidAndMissingRevisions(t *testing.T) {
	work := t.TempDir()
	if _, err := CachedProject(work, "invalid"); err == nil || !strings.Contains(err.Error(), "invalid registered project revision") {
		t.Fatalf("invalid cached revision = %v", err)
	}
	if _, err := CachedProject(work, strings.Repeat("a", 64)); err == nil {
		t.Fatal("uncached project revision was found")
	}
	if _, _, err := RegisteredProject(work, ""); err == nil {
		t.Fatal("missing current registration was accepted")
	}
	if _, _, err := RegisteredProject(work, "invalid"); err == nil || !strings.Contains(err.Error(), "invalid registered project revision") {
		t.Fatalf("invalid explicit revision = %v", err)
	}
	if _, _, err := RegisteredProject(work, strings.Repeat("b", 64)); err == nil {
		t.Fatal("revision with no archive was accepted")
	}
	if _, err := CacheProject(work, strings.Repeat("c", 64), filepath.Join(work, "missing.tar.gz")); err == nil {
		t.Fatal("missing archive was accepted")
	}
}

func TestUnpackProjectRejectsMalformedAndManifestlessArchives(t *testing.T) {
	work := t.TempDir()
	if _, err := unpackProject(work, strings.Repeat("a", 64), bytes.NewReader([]byte("not gzip"))); err == nil {
		t.Fatal("malformed gzip archive was accepted")
	}
	source := t.TempDir()
	if err := os.WriteFile(filepath.Join(source, "other.txt"), []byte("not a manifest"), 0o600); err != nil {
		t.Fatal(err)
	}
	var archiveData bytes.Buffer
	if _, err := archive.PackWith(source, &archiveData, archive.Options{Gzip: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := unpackProject(work, strings.Repeat("b", 64), bytes.NewReader(archiveData.Bytes())); err == nil {
		t.Fatal("archive without devstack.yml was accepted")
	}
}

func TestArchiveDigestReportsClosedFile(t *testing.T) {
	f, err := os.CreateTemp(t.TempDir(), "archive-*")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := archiveDigest(f); err == nil {
		t.Fatal("closed archive file was hashed")
	}
}
