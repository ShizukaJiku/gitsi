package drop

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/archive"
	"github.com/ShizukaJiku/gitsi/internal/clipboard"
	"github.com/ShizukaJiku/gitsi/internal/mailbox"
)

type failingSourceReader struct{}

func (failingSourceReader) Read([]byte) (int, error) { return 0, errors.New("stdin failed") }

func TestSourceTextStdinAndClipboardCases(t *testing.T) {
	text := "-"
	gotSources, err := sources(nil, &text, "", strings.NewReader("stdin text"), archive.Options{})
	if err != nil || len(gotSources) != 1 || gotSources[0].Name != "text.txt" || gotSources[0].Kind != mailbox.Text || gotSources[0].Size != 10 {
		t.Fatalf("stdin source = %+v, %v", gotSources, err)
	}
	for _, src := range gotSources {
		src.Close()
	}
	if _, err := sources(nil, &text, "", failingSourceReader{}, archive.Options{}); err == nil || !strings.Contains(err.Error(), "stdin failed") {
		t.Fatalf("stdin read error = %v", err)
	}

	now := time.Date(2026, 12, 13, 14, 15, 16, 0, time.UTC)
	imageSource, err := fromClipboard(clipboard.Content{Kind: clipboard.Image, PNG: []byte("png")}, now)
	if err != nil || imageSource.Name != "capture-20261213-141516.png" || imageSource.Kind != mailbox.File || imageSource.Size != 3 {
		t.Fatalf("clipboard image = %+v, %v", imageSource, err)
	}
	textSource, err := fromClipboard(clipboard.Content{Kind: clipboard.Text, Text: "hello"}, now)
	if err != nil || textSource.Name != "clipboard.txt" || textSource.Size != 5 {
		t.Fatalf("clipboard text = %+v, %v", textSource, err)
	}
	for _, content := range []clipboard.Content{{}, {Kind: clipboard.Files, Files: []string{"a"}}} {
		if _, err := fromClipboard(content, now); !errors.Is(err, clipboard.ErrEmpty) {
			t.Errorf("clipboard content %+v error = %v", content, err)
		}
	}
}

func TestFromTextRejectsUnsafeName(t *testing.T) {
	if _, err := fromText("../secret", "body"); err == nil {
		t.Fatal("unsafe text name accepted")
	}
	got, err := fromText("", "")
	if err != nil || got.Name != "text.txt" || got.Size != 0 {
		t.Fatalf("empty named text source = %+v, %v", got, err)
	}
}
