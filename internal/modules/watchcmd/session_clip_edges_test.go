package watchcmd

import (
	"context"
	"errors"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/clipboard"
)

func TestSessionReadPrefersFastTextAndFallsBack(t *testing.T) {
	oldText, oldRead := readText, readClip
	t.Cleanup(func() { readText, readClip = oldText, oldRead })

	readClipCalled := false
	readClip = func(context.Context) (clipboard.Content, error) {
		readClipCalled = true
		return clipboard.Content{Kind: clipboard.Text, Text: "fallback"}, nil
	}
	s := &session{}

	readText = func() (string, bool, error) { return "fast", true, nil }
	got, err := s.read(context.Background())
	if err != nil || got.Text != "fast" || readClipCalled {
		t.Fatalf("fast text = %+v, %v (fallback called %v)", got, err, readClipCalled)
	}

	readText = func() (string, bool, error) { return "", true, nil }
	got, err = s.read(context.Background())
	if !errors.Is(err, clipboard.ErrEmpty) || readClipCalled {
		t.Fatalf("empty fast text = %+v, %v (fallback called %v)", got, err, readClipCalled)
	}

	readText = func() (string, bool, error) { return "", false, errors.New("fast path unavailable") }
	got, err = s.read(context.Background())
	if err != nil || got.Text != "fallback" || !readClipCalled {
		t.Fatalf("fallback text = %+v, %v (fallback called %v)", got, err, readClipCalled)
	}
}

type writingUI struct {
	fakeUI
	err error
}

func (u *writingUI) WriteText(string) error { return u.err }

func TestSessionWriteUsesDesktopForPlainTextAndFallsBack(t *testing.T) {
	oldWrite := writeClip
	t.Cleanup(func() { writeClip = oldWrite })

	fallbackCalls := 0
	writeClip = func(context.Context, clipboard.Content) error {
		fallbackCalls++
		return nil
	}
	s := &session{ui: &writingUI{}}
	if err := s.write(context.Background(), clipboard.Content{Kind: clipboard.Text, Text: "plain"}); err != nil || fallbackCalls != 0 {
		t.Fatalf("desktop write err=%v, fallback calls=%d", err, fallbackCalls)
	}
	if err := s.write(context.Background(), clipboard.Content{Kind: clipboard.Text, Text: "secret", Private: true}); err != nil || fallbackCalls != 1 {
		t.Fatalf("private write err=%v, fallback calls=%d", err, fallbackCalls)
	}

	fallbackCalls = 0
	s.ui = &writingUI{err: errors.New("desktop cannot write")}
	if err := s.write(context.Background(), clipboard.Content{Kind: clipboard.Text, Text: "plain"}); err != nil || fallbackCalls != 1 {
		t.Fatalf("fallback write err=%v, fallback calls=%d", err, fallbackCalls)
	}

	if err := s.write(context.Background(), clipboard.Content{Kind: clipboard.Image, PNG: []byte("png")}); err != nil || fallbackCalls != 2 {
		t.Fatalf("non-text write err=%v, fallback calls=%d", err, fallbackCalls)
	}
}
