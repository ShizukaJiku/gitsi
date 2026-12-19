package app

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

// Sources are ASCII: PowerShell 5.1 mangles the rest on screen. The two exceptions are text other programs require.
func TestSourcesAreASCII(t *testing.T) {
	allowed := map[string]string{
		"internal/clipboard/system_darwin.go": "\u00ab\u00bb", // AppleScript's class literals
		"internal/shellcmd/decode.go":         "\ufffd",
	}
	root := filepath.Join("..", "..")
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		for n, line := range strings.Split(string(data), "\n") {
			for _, r := range line {
				if r >= utf8.RuneSelf && !strings.ContainsRune(allowed[filepath.ToSlash(rel)], r) {
					t.Errorf("%s:%d: %U", filepath.ToSlash(rel), n+1, r)
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
