package devstackcmd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWriteAuthoritiesOncePerAuthorityAndNeverOverAnotherFile(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "corp.pem")
	for range 2 { // again, to keep it up to date
		if err := writeAuthorities(file, map[string][]byte{"db": []byte("one"), "mq": []byte("one"), "sap": []byte("two")}); err != nil {
			t.Fatal(err)
		}
	}
	if raw, err := os.ReadFile(file); err != nil || strings.Count(string(raw), "BEGIN CERTIFICATE") != 2 {
		t.Fatalf("%s %v", raw, err)
	}
	// Another run that reaches fewer destinations, or another environment, does not lose the ones already there.
	if err := writeAuthorities(file, map[string][]byte{"uat": []byte("three")}); err != nil {
		t.Fatal(err)
	}
	if raw, err := os.ReadFile(file); err != nil || strings.Count(string(raw), "BEGIN CERTIFICATE") != 3 {
		t.Fatalf("%s %v", raw, err)
	}
	other := filepath.Join(dir, "notes.txt")
	if err := os.WriteFile(other, []byte("mine"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := writeAuthorities(other, map[string][]byte{"db": []byte("one")}); err == nil {
		t.Error("it must not replace a file that is not certificates")
	}
	if err := writeAuthorities(file, nil); err == nil {
		t.Error("nothing to write must be said")
	}
}
