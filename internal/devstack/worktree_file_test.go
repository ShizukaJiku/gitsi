package devstack

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestReadWorktreeFileCopiesRegularFilesAndSkipsDeletedOnes(t *testing.T) {
	rootDir, dest := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(rootDir, "source.txt"), []byte("contents"), 0o640); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(rootDir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	var digest bytes.Buffer
	if err := readWorktreeFile(root, dest, "deleted.txt", &digest); err != nil || digest.Len() != 0 {
		t.Fatalf("deleted file = %q, %v", digest.String(), err)
	}
	if err := readWorktreeFile(root, dest, "source.txt", &digest); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(filepath.Join(dest, "source.txt")); err != nil || string(got) != "contents" {
		t.Fatalf("copied file = %q, %v", got, err)
	}
	if digest.Len() == 0 {
		t.Fatal("regular file was not included in the digest")
	}
	if err := readWorktreeFile(root, "", "source.txt", &digest); err != nil {
		t.Fatalf("digest-only read: %v", err)
	}
	if err := os.Mkdir(filepath.Join(rootDir, "directory"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := readWorktreeFile(root, dest, "directory", &digest); err == nil || err.Error() != "expected a regular file or symbolic link in the working copy" {
		t.Fatalf("directory entry error = %v", err)
	}
	if err := os.WriteFile(filepath.Join(dest, "source.txt"), []byte("existing"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := readWorktreeFile(root, dest, "source.txt", &digest); err == nil {
		t.Fatal("existing destination file was overwritten")
	}
	blocked := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(blocked, []byte("file"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := readWorktreeFile(root, filepath.Join(blocked, "child"), "source.txt", &digest); err == nil {
		t.Fatal("destination below a file was accepted")
	}
}

func TestReadWorktreeFileValidatesSymlinkTargets(t *testing.T) {
	rootDir, dest := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(rootDir, "target.txt"), []byte("target"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("target.txt", filepath.Join(rootDir, "valid-link")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	if err := os.Symlink("../../outside", filepath.Join(rootDir, "escape-link")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	root, err := os.OpenRoot(rootDir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	var digest bytes.Buffer
	if err := readWorktreeFile(root, dest, "valid-link", &digest); err != nil {
		t.Fatal(err)
	}
	if target, err := os.Readlink(filepath.Join(dest, "valid-link")); err != nil || target != "target.txt" {
		t.Fatalf("copied symlink target = %q, %v", target, err)
	}
	if err := readWorktreeFile(root, dest, "escape-link", &digest); err == nil || err.Error() != "symbolic link must point within the working copy" {
		t.Fatalf("escaping symlink error = %v", err)
	}
	if err := readWorktreeFile(root, dest, "valid-link", &digest); err == nil {
		t.Fatal("existing destination symlink was replaced")
	}
}

// Each link looks fine as text, but on disk "sub/up/.." is the parent of the working copy.
func TestALinkThroughAnotherLinkCannotLeaveTheCopy(t *testing.T) {
	rootDir := t.TempDir()
	if err := os.Mkdir(filepath.Join(rootDir, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	for name, target := range map[string]string{"sub/up": "..", "sub/fine": "../target.txt", "out": "sub/up/.."} {
		if err := os.Symlink(target, filepath.Join(rootDir, filepath.FromSlash(name))); err != nil {
			t.Skipf("symlink unavailable: %v", err)
		}
	}
	root, err := os.OpenRoot(rootDir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	for name, ok := range map[string]bool{"sub/up": true, "sub/fine": true, "out": false} {
		if err := readWorktreeFile(root, "", name, &bytes.Buffer{}); (err == nil) != ok {
			t.Errorf("%s: %v, accepted should be %v", name, err, ok)
		}
	}
}
