package clip

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/clipboard"
)

func TestSlotPutRejectsInvalidAndUnwritableDestinations(t *testing.T) {
	s := &Slot{Dir: t.TempDir()}
	if err := s.Put(Item{ID: "../bad"}, []byte("x")); err == nil || !strings.Contains(err.Error(), "invalid item id") {
		t.Fatalf("invalid id: %v", err)
	}
	file := filepath.Join(t.TempDir(), "blocked")
	if err := os.WriteFile(file, []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := (&Slot{Dir: file}).Put(Item{ID: NewID()}, []byte("x")); err == nil {
		t.Fatal("file used as slot directory was accepted")
	}
}

func TestDecodeRejectsMissingFoldersAndUnknownKinds(t *testing.T) {
	it := Item{ID: NewID(), Kind: KindImage}
	if _, err := (&Sharer{}).decode(it, []byte("png")); err == nil || !strings.Contains(err.Error(), "no folder") {
		t.Fatalf("image without FilesRoot: %v", err)
	}
	if _, err := (&Sharer{FilesRoot: t.TempDir()}).decode(Item{ID: "../bad", Kind: KindImage}, []byte("png")); err == nil {
		t.Fatal("unsafe image id accepted")
	}
	if _, err := (&Sharer{FilesRoot: t.TempDir()}).decode(Item{ID: NewID(), Kind: KindFiles}, []byte("not gzip")); err == nil {
		t.Fatal("malformed file bundle accepted")
	}
	if _, err := (&Sharer{}).decode(Item{ID: NewID(), Kind: "unknown"}, nil); err == nil || !strings.Contains(err.Error(), "unknown kind") {
		t.Fatalf("unknown kind: %v", err)
	}
}

func TestShareReportsReadEncodingAndSendFailures(t *testing.T) {
	var logs, notices []string
	base := func() *Sharer {
		return &Sharer{
			MaxSize: 3,
			Log:     func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) },
			Notify:  func(_, message string) { notices = append(notices, message) },
		}
	}
	s := base()
	s.Read = func(context.Context) (clipboard.Content, error) {
		return clipboard.Content{}, errors.New("read denied")
	}
	if err := s.Share(context.Background(), false); err == nil || !strings.Contains(err.Error(), "read denied") {
		t.Fatalf("clipboard read error = %v", err)
	}
	if len(logs) != 1 || len(notices) != 1 || !strings.Contains(logs[0], "could not read") {
		t.Fatalf("read failure reporting: logs=%v notices=%v", logs, notices)
	}
	logs, notices = nil, nil
	s = base()
	s.Read = func(context.Context) (clipboard.Content, error) {
		return clipboard.Content{Kind: clipboard.Text, Text: "too large"}, nil
	}
	if err := s.Share(context.Background(), false); err == nil || !strings.Contains(err.Error(), "more than") {
		t.Fatalf("oversized clipboard item = %v", err)
	}
	if len(notices) != 1 || !strings.Contains(notices[0], "not sent") {
		t.Fatalf("encode failure reporting: %v", notices)
	}
	logs, notices = nil, nil
	s = base()
	s.MaxSize = 100
	s.Read = func(context.Context) (clipboard.Content, error) {
		return clipboard.Content{Kind: clipboard.Text, Text: "sent"}, nil
	}
	s.Send = func(context.Context, Item, []byte) error { return errors.New("hub offline") }
	if err := s.Share(context.Background(), false); err == nil || !strings.Contains(err.Error(), "hub offline") {
		t.Fatalf("send failure = %v", err)
	}
	if len(notices) != 1 || !strings.Contains(notices[0], "could not send") {
		t.Fatalf("send failure reporting: %v", notices)
	}
}
