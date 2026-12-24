package clip

import (
	"bytes"
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/archive"
	"github.com/ShizukaJiku/gitsi/internal/clipboard"
)

// What a private item leaves on disk is readable by its owner alone.
func TestPrivateItemsAreOwnerOnly(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix permissions")
	}
	src := filepath.Join(t.TempDir(), "secret.txt")
	if err := os.WriteFile(src, []byte("secret"), 0o644); err != nil {
		t.Fatal(err)
	}
	var tarball bytes.Buffer
	if _, err := archive.PackPaths([]string{src}, &tarball, archive.Options{Gzip: true}); err != nil {
		t.Fatal(err)
	}
	for id, c := range map[string]struct {
		kind string
		data []byte
	}{"0123456789abcdef0123456789abcdef": {KindImage, []byte("png")}, "fedcba9876543210fedcba9876543210": {KindFiles, tarball.Bytes()}} {
		s := &Sharer{FilesRoot: t.TempDir(), MaxSize: 1 << 20}
		if _, err := s.decode(Item{ID: id, Kind: c.kind, Private: true}, c.data); err != nil {
			t.Fatal(err)
		}
		err := filepath.WalkDir(filepath.Join(s.FilesRoot, id), func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			info, err := d.Info()
			if err == nil && info.Mode().Perm()&0o077 != 0 {
				t.Errorf("%s: mode %v", p, info.Mode())
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}

// A password that lands on the clipboard between the look at its marks and the reading is not sent either.
func TestAutoDoesNotSendAPasswordCopiedWhileItReads(t *testing.T) {
	fc := &fakeClip{c: clipboard.Content{Kind: clipboard.Text, Text: "s3cret"}}
	s, out, _ := newSharer(t, fc)
	looks := 0
	s.Private = func() bool { looks++; return looks > 1 }
	if err := s.Share(context.Background(), true); err != nil || len(*out) != 0 {
		t.Fatalf("sent %d, %v", len(*out), err)
	}
}
