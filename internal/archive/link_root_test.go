package archive

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
)

// A folder named through a link (a junction on Windows) is sent with its content; links below it are still left out.
func TestLinkedFolderIsPackedWithItsContent(t *testing.T) {
	base := t.TempDir()
	real, link := filepath.Join(base, "real"), filepath.Join(base, "link")
	write(t, filepath.Join(real, "sub", "a.zip"), "content")
	linkDir(t, real, link)
	linkDir(t, t.TempDir(), filepath.Join(real, "inner"))

	var b bytes.Buffer
	st, err := PackWith(link, &b, Options{})
	if err != nil || st.Files != 1 || st.Skipped != 1 {
		t.Fatalf("PackWith: %+v, %v", st, err)
	}
	if got := names(t, b.Bytes()); !slices.Equal(got, []string{"sub/", "sub/a.zip"}) {
		t.Errorf("PackWith entries: %v", got)
	}
	b.Reset()
	if _, err := PackPaths([]string{link}, &b, Options{}); err != nil {
		t.Fatal(err)
	}
	if got := names(t, b.Bytes()); !slices.Equal(got, []string{"link/", "link/sub/", "link/sub/a.zip"}) {
		t.Errorf("PackPaths entries: %v", got)
	}
	if n, err := TreeSize([]string{link}, 0); n != int64(len("content")) || err != nil {
		t.Errorf("TreeSize: %d, %v", n, err)
	}
	if _, err := TreeSize([]string{link}, 1); !errors.Is(err, ErrTooLarge) {
		t.Errorf("TreeSize over the limit: %v", err)
	}
	if !MostlyCompressed(link) {
		t.Error("MostlyCompressed did not look inside the link")
	}
}

func linkDir(t *testing.T, target, link string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		if out, err := exec.Command("cmd.exe", "/d", "/c", "mklink", "/J", link, target).CombinedOutput(); err != nil {
			t.Skipf("junctions are not available: %v %s", err, out)
		}
	} else if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
}
