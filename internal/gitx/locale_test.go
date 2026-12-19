package gitx

import (
	"context"
	"strings"
	"testing"
)

// Decisions are taken from git's messages, so git answers in English whatever the user's locale says.
func TestGitRunsInEnglish(t *testing.T) {
	t.Setenv("LC_ALL", "es_ES.UTF-8")
	t.Setenv("LANGUAGE", "es")
	for name, run := range map[string]Runner{"exec": ExecRunner, "env": EnvRunner("GIT_TERMINAL_PROMPT=0")} {
		out, errOut, err := run(context.Background(), t.TempDir(), "-c", "alias.lang=!echo $LC_ALL $LANGUAGE", "lang")
		if err != nil || strings.TrimSpace(out) != "C C" {
			t.Errorf("%s: %q %q %v", name, out, errOut, err)
		}
	}
}
