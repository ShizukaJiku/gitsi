package remote

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/fsx"
	"github.com/ShizukaJiku/gitsi/internal/gitx"
	"github.com/ShizukaJiku/gitsi/internal/transport"
)

// One working clone serves every run -repo of a repo. Its lock file, beside the clone, is held by the hub while it prepares the
// folder and by the shell of a foreground run while the command runs; a run starts only if the folder is still its snapshot.

var commitRe = regexp.MustCompile(`^[0-9a-f]{40}([0-9a-f]{24})?$`)

func runLockPath(work string) string { return work + ".run-lock" }

// lockClone takes the working clone's lock, waiting only for another preparation.
func lockClone(work string) (func(), error) {
	release, err := fsx.Lock(runLockPath(work), 2*time.Second)
	if err != nil {
		return nil, fmt.Errorf("another run -repo is using the hub's working clone %s: try again when it ends (%w)", work, err)
	}
	now := time.Now()
	_ = os.Chtimes(runLockPath(work), now, now) // the last use, for retention
	return release, nil
}

// preparedFile, in the clone's .git, is the commit it was last prepared with: HEAD moves when the command commits.
const preparedFile = "gitsi-prepared"

// checkPrepared refuses a working clone that was prepared for another run since commit.
func checkPrepared(work, commit string) error {
	last, err := fsx.ReadFileRetry(filepath.Join(work, ".git", preparedFile))
	if err != nil || string(last) != commit {
		return fmt.Errorf("another run -repo replaced the folder in %s: run it again", work)
	}
	return nil
}

// checkHead refuses a working clone that no longer holds the commit the edge sent.
func checkHead(ctx context.Context, work, commit string) error {
	args := []string{"-C", work, "rev-parse", "HEAD"}
	if runtime.GOOS == "windows" {
		args = append([]string{"-c", "safe.directory=" + work}, args...)
	}
	head, err := gitx.New("").Out(ctx, args...)
	if err != nil {
		return err
	}
	if head != commit {
		return fmt.Errorf("another run -repo replaced the folder in %s: run it again", work)
	}
	return nil
}

// claimedCommand wraps the line of a foreground run -repo so the hub's shell holds the clone's lock while it runs. work and
// commit are already validated (no quotes).
func claimedCommand(hubOS, work, commit, line string) string {
	const busy = "gitsi: another run -repo is using this working clone: try again when it ends"
	const moved = "gitsi: another run -repo replaced the folder before this one started: run it again"
	lock := runLockPath(work)
	if transport.IsWindows(hubOS) {
		return "try { $gitsiRun = [IO.File]::Open('" + lock + "', 'OpenOrCreate', 'ReadWrite', 'None') } catch { [Console]::Error.WriteLine('" + busy + "'); exit 1 }; " +
			"if ((git -c 'safe.directory=" + work + "' -C '" + work + "' rev-parse HEAD) -ne '" + commit + "') { [Console]::Error.WriteLine('" + moved + "'); exit 1 }; " +
			line
	}
	// flock(1) is Linux's; perl locks the same descriptor where there is none. The command runs with descriptor 9 closed, so
	// what it leaves running does not keep the clone locked.
	return strings.Join([]string{
		"exec 9<>'" + lock + "' || exit 1",
		"if command -v flock >/dev/null 2>&1; then flock -n 9; elif command -v perl >/dev/null 2>&1; then perl -e 'open(my $f, \"+<&=\", 9) or exit 1; exit(flock($f, 6) ? 0 : 1)'; fi || { echo '" + busy + "' >&2; exit 1; }",
		"[ \"$(git -C '" + work + "' rev-parse HEAD)\" = '" + commit + "' ] || { echo '" + moved + "' >&2; exit 1; }",
		"{",
		line,
		"} 9>&-",
	}, "\n")
}
