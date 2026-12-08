package devstack

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestMissingToolNamesTheFolderBehindALink(t *testing.T) {
	root := t.TempDir()
	real, link := filepath.Join(root, "1.2.3"), filepath.Join(root, "current")
	if err := os.MkdirAll(filepath.Join(real, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	makeLink(t, link, real)
	// the session finds the tool only through the real folder
	look := func(p string) (string, error) {
		if strings.Contains(p, "1.2.3") {
			return p, nil
		}
		return "", errors.New("not found")
	}
	got := missingTool("mvn", []string{root, filepath.Join(link, "bin")}, look)
	if !strings.Contains(got, "cannot follow") || !strings.HasSuffix(got, filepath.Join("1.2.3", "bin")) {
		t.Fatal(got)
	}
	got = missingTool("mvn", []string{root}, look)
	if !strings.Contains(got, "PATH of this session") || !strings.Contains(got, "Get-Command mvn") {
		t.Fatal(got)
	}
}

func TestJDKProblem(t *testing.T) {
	t.Setenv("JDK_17", "")
	t.Setenv("JAVA_HOME", "")
	works, broken := func() error { return nil }, func() error { return errors.New("crash") }
	if got := jdkProblem("17", map[string]string{"JDK_17": t.TempDir()}, works); !strings.Contains(got, "has no bin/javac") {
		t.Fatal(got)
	}
	if got := jdkProblem("17", nil, broken); !strings.Contains(got, "set JDK_17") {
		t.Fatal(got)
	}
	if got := jdkProblem("17", nil, works); got != "" {
		t.Fatal(got)
	}
}

// makeLink is a junction on Windows, as package managers create: it needs no privilege.
func makeLink(t *testing.T, link, target string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		if out, err := exec.Command("cmd", "/c", "mklink", "/J", link, target).CombinedOutput(); err != nil {
			t.Fatalf("%v %s", err, out)
		}
	} else if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
}
