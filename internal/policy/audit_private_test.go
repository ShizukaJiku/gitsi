package policy

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/config"
)

// DEL is a control character like the rest: it never reaches the log.
func TestAuditStripsDEL(t *testing.T) {
	if got := oneField("a\x7fb\tc"); got != "a b c" {
		t.Fatalf("%q", got)
	}
}

func TestAuditAndConfigAreOwnerOnly(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix permissions")
	}
	dir := filepath.Dir(home(t))
	cfg := config.Default()
	if err := Set(cfg, Send, true); err != nil { // writes both files
		t.Fatal(err)
	}
	for _, name := range []string{"audit.log", "config.json"} {
		st, err := os.Stat(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		if st.Mode().Perm() != 0o600 {
			t.Errorf("%s: mode %v", name, st.Mode())
		}
	}
}
