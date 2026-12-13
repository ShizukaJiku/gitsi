package devstackcmd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSessionDockerConfigDropsTheCredentialStoreOnly(t *testing.T) {
	user, own := t.TempDir(), filepath.Join(t.TempDir(), "docker-ssh")
	original := `{"auths":{"stored.example":{},"inline.example":{"auth":"eDp5"}},"credsStore":"desktop",` +
		`"credHelpers":{"a.example":"x"},"currentContext":"other"}`
	meta := filepath.Join(user, "contexts", "meta", "abc", "meta.json")
	for p, text := range map[string]string{filepath.Join(user, "config.json"): original, meta: "{}"} {
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 { // every request writes it again
		if err := sessionDockerConfig(user, own); err != nil {
			t.Fatal(err)
		}
	}
	b, err := os.ReadFile(filepath.Join(own, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	got := string(b)
	for _, want := range []string{`"gitsi.invalid"`, `"inline.example"`, `"currentContext": "other"`, "cli-plugins"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %s in %s", want, got)
		}
	}
	for _, gone := range []string{"credsStore", "credHelpers", "stored.example"} {
		if strings.Contains(got, gone) {
			t.Errorf("%s must not be copied: %s", gone, got)
		}
	}
	if _, err := os.Stat(filepath.Join(own, "contexts", "meta", "abc", "meta.json")); err != nil {
		t.Error(err)
	}
	if b, _ := os.ReadFile(filepath.Join(user, "config.json")); string(b) != original {
		t.Error("the user's configuration must not change")
	}
	if err := sessionDockerConfig(t.TempDir(), own); err != nil {
		t.Errorf("an account that never configured Docker: %v", err)
	}
}

func TestSessionDockerConfigRejectsMalformedSourceAndOutput(t *testing.T) {
	user := t.TempDir()
	if err := os.WriteFile(filepath.Join(user, "config.json"), []byte(`{`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := sessionDockerConfig(user, filepath.Join(t.TempDir(), "output")); err == nil {
		t.Fatal("malformed Docker config accepted")
	}
	if err := os.Remove(filepath.Join(user, "config.json")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(user, "contexts"), []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := sessionDockerConfig(user, filepath.Join(t.TempDir(), "output")); err == nil {
		t.Fatal("non-directory contexts path accepted")
	}
	blocked := filepath.Join(t.TempDir(), "output")
	if err := os.WriteFile(blocked, []byte("file"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := sessionDockerConfig(t.TempDir(), blocked); err == nil {
		t.Fatal("file used as output directory accepted")
	}
}
