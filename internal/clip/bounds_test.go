package clip

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/archive"
	"github.com/ShizukaJiku/gitsi/internal/clipboard"
)

func TestSlotTTL(t *testing.T) {
	now := time.Now()
	for age, delivered := range map[time.Duration]bool{9*time.Minute + 59*time.Second: true, 10*time.Minute + time.Second: false} {
		s := &Slot{Dir: t.TempDir()}
		it := item(KindText, []byte("one"))
		it.Time = now.Add(-age)
		if err := s.Put(it, []byte("one")); err != nil {
			t.Fatal(err)
		}
		if _, ok := s.Current(now); ok != delivered {
			t.Errorf("%v old: delivered = %v", age, ok)
		}
	}
}

func TestRepeatWindow(t *testing.T) {
	at := time.Now()
	s := &Sharer{}
	s.lastOut = Item{SHA256: "same", Time: at}
	for after, repeat := range map[time.Duration]bool{4900 * time.Millisecond: true, 5100 * time.Millisecond: false} {
		if got := s.justSent(Item{SHA256: "same", Time: at.Add(after)}); got != repeat {
			t.Errorf("%v later: repeat = %v", after, got)
		}
	}
}

// A small compressed item that expands a thousandfold is refused and leaves nothing on disk.
func TestReceivedFilesAreBoundedOnDisk(t *testing.T) {
	src := filepath.Join(t.TempDir(), "zeros")
	if err := os.WriteFile(src, make([]byte, 16<<20+1), 0o600); err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	if _, err := archive.PackPaths([]string{src}, &b, archive.Options{Gzip: true}); err != nil {
		t.Fatal(err)
	}
	s := &Sharer{FilesRoot: t.TempDir(), MaxSize: 1 << 20}
	id := NewID()
	if _, err := s.decode(Item{ID: id, Kind: KindFiles}, b.Bytes()); err == nil {
		t.Fatal("16 times the limit must be refused")
	}
	if _, err := os.Stat(filepath.Join(s.FilesRoot, id)); !os.IsNotExist(err) {
		t.Fatalf("the refused item stays on disk: %v", err)
	}
}

func TestCopiedFilesOverTheLimitAreNotSent(t *testing.T) {
	src := filepath.Join(t.TempDir(), "big")
	if err := os.WriteFile(src, make([]byte, 1<<20+1), 0o600); err != nil {
		t.Fatal(err)
	}
	s := &Sharer{MaxSize: 1 << 20}
	_, _, err := s.encode(clipboard.Content{Kind: clipboard.Files, Files: []string{src}})
	if err == nil || !strings.Contains(err.Error(), "the copied files take more than 1.0 MiB (clip.max_size_mb)") {
		t.Fatalf("%v", err)
	}
}
