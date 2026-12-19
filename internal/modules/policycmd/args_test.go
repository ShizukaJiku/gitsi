package policycmd

import (
	"context"
	"io"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/module"
)

// --yes is the same flag as -yes, and a word too many is a mistake, not something to skip.
func TestPolicySetParsesItsArguments(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("USERPROFILE", dir)
	cfg := config.Default()
	env := &module.Env{Config: cfg, Stdin: strings.NewReader(""), Stdout: io.Discard, Stderr: io.Discard}
	if err := run(context.Background(), env, []string{"set", "clip", "on", "--yes"}); err != nil || !cfg.Policy.AllowClip {
		t.Fatalf("--yes: %v", err)
	}
	if err := run(context.Background(), env, []string{"set", "clip", "off", "typo"}); err == nil || !cfg.Policy.AllowClip {
		t.Fatalf("an extra argument: %v", err)
	}
}
