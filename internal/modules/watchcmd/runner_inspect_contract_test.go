package watchcmd

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/workdirs"
)

func TestExecSelfRunsTheCurrentProgram(t *testing.T) {
	out, err := execSelf(context.Background(), "-test.run=^TestSelfRunnerChild$", "--")
	if err != nil || !strings.Contains(out, "SELF_RUNNER_CHILD_OK") {
		t.Fatalf("execSelf = %q, %v", out, err)
	}
}

func TestSelfRunnerChild(t *testing.T) {
	fmt.Println("SELF_RUNNER_CHILD_OK")
}

func TestInspectFolderReportsBridgeTrackingState(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("requires Git")
	}
	root := t.TempDir()
	seed := filepath.Join(root, "seed")
	bare := filepath.Join(root, "bridge.git")
	work := filepath.Join(root, "work")
	for _, dir := range []string{seed, bare, work} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	runGit := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_CONFIG_COUNT=2", "GIT_CONFIG_KEY_0=user.name", "GIT_CONFIG_VALUE_0=Test", "GIT_CONFIG_KEY_1=user.email", "GIT_CONFIG_VALUE_1=test@example.invalid")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v in %s: %v: %s", args, dir, err, out)
		}
	}
	runGit(seed, "init", "--quiet", "-b", "main")
	if err := os.WriteFile(filepath.Join(seed, "base.txt"), []byte("base\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runGit(seed, "add", "base.txt")
	runGit(seed, "commit", "--quiet", "-m", "base")
	runGit(root, "clone", "--quiet", "--bare", seed, bare)
	runGit(root, "clone", "--quiet", "--branch", "main", "--origin", "bridge", bare, work)
	if err := os.WriteFile(filepath.Join(work, "ahead.txt"), []byte("ahead\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runGit(work, "add", "ahead.txt")
	runGit(work, "commit", "--quiet", "-m", "ahead")
	if err := os.WriteFile(filepath.Join(work, "untracked.txt"), []byte("dirty\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	got := inspectFolder(context.Background(), workdirs.Dir{Repo: "sample", Path: work}, []string{"bridge", "origin"}, false)
	if got.Repo != "sample" || got.Path != work || got.Branch != "main" || got.Remote != "bridge" || got.Ahead != 1 || got.Behind != 0 || !got.OnBridge || got.Changed != 1 {
		t.Fatalf("inspectFolder = %+v", got)
	}
}
