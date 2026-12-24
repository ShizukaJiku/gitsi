package remote

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/ShizukaJiku/gitsi/internal/fsx"
	"github.com/ShizukaJiku/gitsi/internal/gitx"
	"github.com/ShizukaJiku/gitsi/internal/procx"
)

// sendResult leaves target in the outbox with the hub's gitsi: for the edge to, when given (the shared mailbox), or every edge.
func sendResult(ctx context.Context, bin, target, to string) (string, error) {
	if _, err := os.Stat(target); err != nil {
		return "", err
	}
	args := []string{"send", target}
	if to != "" {
		args = []string{"send", "-to", to, target}
	}
	out, err := procx.Background(exec.CommandContext(ctx, bin, args...)).CombinedOutput()
	return string(out), err
}

// prepareClone refreshes the detached checkout to commit ("" = the last snapshot pushed) while retaining ignored build caches.
func prepareClone(ctx context.Context, bridge, work, commit string) error {
	git := func(args ...string) error {
		// Windows SSH-created folders may belong to the Administrators group.
		if runtime.GOOS == "windows" {
			args = append([]string{"-c", "safe.directory=" + bridge, "-c", "safe.directory=" + work}, args...)
		}
		cmd := exec.CommandContext(ctx, "git", args...)
		if cmd.Err != nil {
			return fmt.Errorf("git is required on the hub to prepare a repository: %w", cmd.Err)
		}
		out, err := procx.Background(cmd).CombinedOutput()
		if err != nil {
			return fmt.Errorf("prepare %s: %w: %s", work, err, strings.TrimSpace(string(out)))
		}
		return nil
	}
	if _, err := os.Stat(filepath.Join(work, ".git")); os.IsNotExist(err) {
		if err := os.MkdirAll(filepath.Dir(work), 0700); err != nil {
			return err
		}
		if err := git("clone", "--quiet", "--no-checkout", "--", bridge, work); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	gitx.Unlock(work)
	if err := git("-C", work, "fetch", "--quiet", "--force", bridge, "+"+runRef+":"+runRef); err != nil {
		return err
	}
	marker := filepath.Join(work, ".git", preparedFile)
	if err := os.Remove(marker); err != nil && !os.IsNotExist(err) {
		return err
	}
	target := runRef
	if commit != "" {
		// another edge's push may have moved the ref: the bridge still holds the object, so it is asked for by hash
		if err := git("-C", work, "fetch", "--quiet", bridge, commit); err != nil {
			return err
		}
		target = commit
	}
	if err := git("-C", work, "checkout", "--quiet", "--force", "--detach", target); err != nil {
		return err
	}
	if err := git("-C", work, "clean", "--quiet", "-fd"); err != nil {
		return err
	}
	return fsx.WriteFileAtomic(marker, []byte(commit), 0o600)
}
