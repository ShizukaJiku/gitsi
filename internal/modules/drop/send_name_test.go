package drop

import (
	"os"
	"path/filepath"
	"testing"
)

// -name names a text: with paths it would be ignored, and the user would believe the file was renamed.
func TestSendRejectsNameWithPaths(t *testing.T) {
	p := filepath.Join(t.TempDir(), "report.pdf")
	if err := os.WriteFile(p, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := checkSendArgs([]string{p}, nil, "other.pdf", nil); err == nil {
		t.Fatal("-name with a path was accepted")
	}
}
