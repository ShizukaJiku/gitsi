package devstack

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestToolProblemsNameWhatIsMissingAndWhereItIs(t *testing.T) {
	home := t.TempDir()
	t.Setenv("USERPROFILE", home)
	t.Setenv("HOME", home)
	folder := func(name string) string { return filepath.Join(home, ".jdks", name) }
	for name, version := range map[string]string{"a-8": "1.8.0_392", "b-17": "17.0.9", "c-17": "17", "d-1": "11.0.1"} {
		if err := os.MkdirAll(folder(name), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(folder(name), "release"), []byte("IMPLEMENTOR=\"x\"\nJAVA_VERSION=\""+version+"\"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, v := range []string{"8", "17", "21"} {
		t.Setenv("JDK_"+v, "")
	}
	t.Setenv("JDK_11", filepath.Join(home, "not-there"))
	good := filepath.Join(home, "good") // it has a compiler: nothing to say
	if err := os.MkdirAll(filepath.Join(good, "bin"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, javac := range []string{"javac", "javac.exe"} {
		if err := os.WriteFile(filepath.Join(good, "bin", javac), nil, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("JDK_25", good)
	got := ToolProblems([]string{"git", "gitsi-no-such-tool"}, []string{"8", "17", "21", "25", "11"})
	want := []string{"gitsi-no-such-tool", folder("a-8"), folder("c-17"), "JDK_21 is not set: set it", "JDK_11"}
	if len(got) != len(want) {
		t.Fatalf("%d problems, want %d:\n%s", len(got), len(want), strings.Join(got, "\n"))
	}
	for i := range want {
		if !strings.Contains(got[i], want[i]) {
			t.Errorf("problem %d: %q does not say %q", i, got[i], want[i])
		}
	}
	if strings.Contains(got[4], "is not set") {
		t.Errorf("JDK_11 is set, to a folder that is not a JDK: %q", got[4])
	}
}
