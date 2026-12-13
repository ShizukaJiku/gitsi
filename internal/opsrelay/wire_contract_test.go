package opsrelay

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDefaultDirUsesTheUsersPrivateHome(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	got, err := DefaultDir()
	if err != nil || got != filepath.Join(home, ".gitsi", "ops") {
		t.Fatalf("DefaultDir = %q, %v", got, err)
	}
	if err := os.MkdirAll(got, 0o700); err != nil {
		t.Fatal(err)
	}
}
