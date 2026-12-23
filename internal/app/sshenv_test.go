package app

import (
	"io"
	"os"
	"strings"
	"testing"
)

// The ssh.exe of Windows started by a session of its sshd takes that session's variable for its own, and never ends.
func TestTheStateOfTheSSHServerIsNotInherited(t *testing.T) {
	const name = "c28fc6f98a2c44abbbd89d6a3037d0d9_POSIX_FD_STATE"
	t.Setenv(name, "AAAAAAAAAAAA")
	if code := Run(t.Context(), []string{"version"}, strings.NewReader(""), io.Discard, io.Discard); code != 0 {
		t.Fatalf("exit %d", code)
	}
	if v, ok := os.LookupEnv(name); ok {
		t.Errorf("what gitsi starts inherits %q", v)
	}
}
