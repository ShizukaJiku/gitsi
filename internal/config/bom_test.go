package config

import (
	"os"
	"testing"
)

// Windows PowerShell 5.1 and some editors save UTF-8 with a mark in front: the file is the same configuration.
func TestLoadAcceptsABOM(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("USERPROFILE", os.Getenv("HOME"))
	cfg := Default()
	cfg.Role = RoleHub
	if err := cfg.Update(func(c *Config) error { c.Role = RoleHub; return nil }); err != nil {
		t.Fatal(err)
	}
	p, err := Path()
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(p)
	if err == nil {
		err = os.WriteFile(p, append([]byte{0xef, 0xbb, 0xbf}, b...), 0o600)
	}
	if err != nil {
		t.Fatal(err)
	}
	if got, err := Load(); err != nil || got.Role != RoleHub {
		t.Fatal(err)
	}
}
