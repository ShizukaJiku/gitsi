package update

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestCheckPlatformAcceptsOnlyWhatThisMachineRuns(t *testing.T) {
	self, err := os.Executable() // the test binary: built for this machine
	if err != nil {
		t.Fatal(err)
	}
	if err := checkPlatform(self); err != nil {
		t.Fatalf("this machine's own binary must pass: %v", err)
	}
	other := map[string]string{"amd64": "arm64", "arm64": "amd64"}[runtime.GOARCH]
	emulated := runtime.GOARCH == "amd64" && (runtime.GOOS == "windows" || runtime.GOOS == "darwin")
	if err := checkFor(self, runtime.GOOS, other); (err == nil) != emulated {
		t.Errorf("a %s binary on a %s machine: %v (emulated: %v)", runtime.GOARCH, other, err, emulated)
	}
	otherOS := map[bool]string{true: "linux", false: "windows"}[runtime.GOOS == "windows"]
	if err := checkFor(self, otherOS, runtime.GOARCH); err == nil || !strings.Contains(err.Error(), "not a "+otherOS) {
		t.Errorf("a %s binary must not pass as %s: %v", runtime.GOOS, otherOS, err)
	}
	text := filepath.Join(t.TempDir(), "gitsi.exe")
	os.WriteFile(text, []byte("fresh"), 0o644)
	if err := checkPlatform(text); err == nil {
		t.Error("a file that is not an executable must not pass")
	}
}
