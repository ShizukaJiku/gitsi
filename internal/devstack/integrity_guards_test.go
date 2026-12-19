package devstack

import (
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// linkTo makes link point at the folder target: a symlink, or a junction, which Windows lets any user create.
func linkTo(t *testing.T, target, link string) {
	t.Helper()
	if os.Symlink(target, link) == nil {
		return
	}
	if runtime.GOOS == "windows" {
		if out, err := exec.Command("cmd.exe", "/d", "/c", "mklink", "/J", link, target).CombinedOutput(); err == nil {
			return
		} else {
			t.Skipf("links are not available: %v %s", err, out)
		}
	}
	t.Skip("links are not available")
}

func saysIt(t *testing.T, name string, err error, want string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("%s: got %v, want %q", name, err, want)
	}
}

// Links are not packed, hashed or merged as if they were files of the project.
func TestLinksAreRefusedAsProjectFiles(t *testing.T) {
	dir := t.TempDir()
	for _, folder := range []string{"config", FragmentsDir} {
		if err := os.Mkdir(filepath.Join(dir, folder), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	manifest := filepath.Join(dir, "devstack.yml")
	if err := os.WriteFile(manifest, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	linkTo(t, t.TempDir(), filepath.Join(dir, "config", "linked"))
	saysIt(t, "bundle", Bundle(manifest, Manifest{Files: []string{"config"}}, &bytes.Buffer{}), "project files must be regular files")
	_, err := hashInputs(dir, []string{"config"})
	saysIt(t, "inputs", err, "project inputs must be regular files")
	linkTo(t, t.TempDir(), filepath.Join(dir, FragmentsDir, "extra.yml"))
	_, err = Fragments(manifest)
	saysIt(t, "fragments", err, "manifest fragments must be regular files")
}

func TestPrivateValuesAreNotWrittenThroughALink(t *testing.T) {
	e := fixture(t)
	e.Manifest.Environments = map[string]Environment{"local": {Private: "private/values.json"}}
	if err := os.MkdirAll(filepath.Join(e.Work, "real"), 0o700); err != nil {
		t.Fatal(err)
	}
	// relative and inside the workspace: nothing else refuses it. A junction is absolute, so it would be refused earlier.
	if err := os.Symlink("real", filepath.Join(e.Work, "private")); err != nil {
		t.Skipf("symbolic links are not available: %v", err)
	}
	saysIt(t, "link", e.UpdateValues(false, map[string]string{"A": "b"}), "must be a directory inside the workspace")
}

func TestProjectArchiveChecks(t *testing.T) {
	archive := filepath.Join(t.TempDir(), "p.tar.gz")
	if err := os.WriteFile(archive, []byte("not the announced content"), 0o600); err != nil {
		t.Fatal(err)
	}
	saysIt(t, "digest", InstallRegistered(t.TempDir(), strings.Repeat("a", 64), archive), "different SHA-256")
	old := archiveLimit
	defer func() { archiveLimit = old }()
	archiveLimit = 4
	saysIt(t, "size", InstallRegistered(t.TempDir(), strings.Repeat("a", 64), archive), "exceeds the limit")
}

// The override must be a repository root, its file names must stay inside it, and a file that changes while it is read fails.
func TestWorkingCopyChecks(t *testing.T) {
	answer := func(top string, files string) Engine {
		return Engine{Run: func(_ context.Context, _ string, _ map[string]string, _ io.Reader, args ...string) ([]byte, error) {
			switch joined := strings.Join(args, " "); {
			case strings.Contains(joined, "--show-toplevel"):
				return []byte(top + "\n"), nil
			case strings.Contains(joined, "ls-files"):
				return []byte(files), nil
			case strings.Contains(joined, "--abbrev-ref"):
				return []byte("main\n"), nil
			}
			return []byte(strings.Repeat("a", 40) + "\n"), nil
		}}
	}
	dir := t.TempDir()
	_, err := answer(filepath.Dir(dir), "").readWorktree(t.Context(), dir, "")
	saysIt(t, "not the root", err, "repository root")
	_, err = answer(dir, "../outside\x00").readWorktree(t.Context(), dir, "")
	saysIt(t, "path outside", err, "invalid path in working copy")

	path := filepath.Join(dir, "a.txt")
	if err := os.WriteFile(path, []byte("content"), 0o600); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	// the header of the file is written between reading its size and copying it
	shrink := writerFunc(func(p []byte) (int, error) { return len(p), os.Truncate(path, 1) })
	saysIt(t, "changed", readWorktreeFile(root, "", "a.txt", shrink), "changed while reading")
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }
