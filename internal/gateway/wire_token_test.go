package gateway

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReadTokenValidationAndSecretHandling(t *testing.T) {
	if _, err := ReadToken(""); err == nil || !strings.Contains(err.Error(), "-token-file") {
		t.Fatalf("empty path: %v", err)
	}
	missing := filepath.Join(t.TempDir(), "missing")
	if _, err := ReadToken(missing); err == nil || strings.Contains(err.Error(), "secret contents") {
		t.Fatalf("missing file error should be returned without secret data: %v", err)
	}
	for name, data := range map[string]string{
		"short":     strings.Repeat("x", 31),
		"multiline": strings.Repeat("x", 32) + "\nsecond line",
		"oversized": strings.Repeat("x", 513),
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "token")
			if err := os.WriteFile(path, []byte(data), 0600); err != nil {
				t.Fatal(err)
			}
			if got, err := ReadToken(path); err == nil || got != "" {
				t.Fatalf("ReadToken(%s) = %q, %v", name, got, err)
			}
		})
	}
	path := filepath.Join(t.TempDir(), "token")
	want := strings.Repeat("s", 40)
	if err := os.WriteFile(path, []byte(" \n"+want+" \n"), 0600); err != nil {
		t.Fatal(err)
	}
	if got, err := ReadToken(path); err != nil || got != want {
		t.Fatalf("valid token = %q, %v", got, err)
	}
}
