package archive

import (
	"archive/tar"
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// The executable bits travel; setuid, setgid and sticky never do.
func TestUnpackKeepsOnlyTheExecutableBits(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows has no executable bit")
	}
	var b bytes.Buffer
	w := tar.NewWriter(&b)
	for name, mode := range map[string]int64{"run.sh": 0o755, "setuid": 0o7755, "data": 0o600} {
		if err := w.WriteHeader(&tar.Header{Name: name, Mode: mode, Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	dest := t.TempDir()
	if err := Unpack(&b, dest, 0); err != nil {
		t.Fatal(err)
	}
	for name, executable := range map[string]bool{"run.sh": true, "setuid": true, "data": false} {
		st, err := os.Stat(filepath.Join(dest, name))
		if err != nil {
			t.Fatal(err)
		}
		if got := st.Mode()&0o100 != 0; got != executable {
			t.Errorf("%s: mode %v", name, st.Mode())
		}
		if st.Mode()&(os.ModeSetuid|os.ModeSetgid|os.ModeSticky) != 0 {
			t.Errorf("%s: mode %v", name, st.Mode())
		}
	}
}
