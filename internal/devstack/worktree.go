package devstack

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
)

// WorktreeVersion records the exact local sources selected for a build.
type WorktreeVersion struct {
	Commit string `json:"commit"`
	Branch string `json:"branch"`
	Digest string `json:"digest"`
	Dirty  bool   `json:"dirty"`
}

func gitCommand(args ...string) []string {
	if runtime.GOOS == "windows" {
		// Git for Windows also needs this during fetch, when index-pack writes
		// files below .git inside a nested workspace.
		return append([]string{"git", "-c", "core.longpaths=true"}, args...)
	}
	return append([]string{"git"}, args...)
}

func (e Engine) worktreeGit(ctx context.Context, dir string, args ...string) ([]byte, error) {
	env := map[string]string{
		"GIT_OPTIONAL_LOCKS":  "0",
		"GIT_NO_LAZY_FETCH":   "1",
		"GIT_TERMINAL_PROMPT": "0",
	}
	options := append([]string{"-c", "protocol.allow=never", "-c", "protocol.file.allow=always"}, args...)
	return e.Run(ctx, dir, env, nil, gitCommand(options...)...)
}

func (e Engine) readWorktree(ctx context.Context, dir, dest string) (WorktreeVersion, error) {
	var result WorktreeVersion
	top, err := e.worktreeGit(ctx, dir, "rev-parse", "--show-toplevel")
	if err != nil {
		return result, errors.New("working copy must be a Git repository")
	}
	rootInfo, rootErr := os.Stat(strings.TrimSpace(string(top)))
	dirInfo, dirErr := os.Stat(dir)
	if rootErr != nil || dirErr != nil || !os.SameFile(rootInfo, dirInfo) {
		return result, errors.New("point the worktree override at the repository root")
	}
	out, err := e.worktreeGit(ctx, dir, "rev-parse", "--verify", "HEAD^{commit}")
	result.Commit = strings.TrimSpace(string(out))
	if err != nil || !commitPattern.MatchString(result.Commit) {
		return result, errors.New("working copy needs a local commit")
	}
	out, err = e.worktreeGit(ctx, dir, "rev-parse", "--abbrev-ref", "HEAD")
	if err != nil {
		return result, errors.New("cannot read the working copy branch")
	}
	result.Branch = strings.TrimSpace(string(out))
	out, err = e.worktreeGit(ctx, dir, "status", "--porcelain=v1", "-z", "--untracked-files=normal")
	if err != nil {
		return result, errors.New("cannot read the working copy status")
	}
	result.Dirty = len(out) > 0
	out, err = e.worktreeGit(ctx, dir, "ls-files", "--cached", "--others", "--exclude-standard", "-z")
	if err != nil {
		return result, errors.New("cannot list files in the working copy")
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return result, err
	}
	defer root.Close()
	names := strings.Split(string(out), "\x00")
	slices.Sort(names)
	h := sha256.New()
	for _, name := range slices.Compact(names) {
		if name == "" {
			continue
		}
		// Git lists another repository it does not track as its folder, with a slash
		if nested, ok := strings.CutSuffix(name, "/"); ok {
			e.report("Warning: " + nested + " is another Git repository inside the working copy: it is left out")
			continue
		}
		if name == "." || !fs.ValidPath(name) || !filepath.IsLocal(filepath.FromSlash(name)) {
			return result, fmt.Errorf("invalid path in working copy: %q", name)
		}
		// a folder listed as an entry is a submodule, or a tracked file that a folder replaced
		if info, err := root.Lstat(name); err == nil && info.IsDir() {
			if _, err := root.Lstat(path.Join(name, ".git")); err == nil {
				return result, fmt.Errorf("%s is a submodule: a working copy with checked out submodules is not supported (git submodule deinit %s leaves it out, as in a build from the mirror)", name, name)
			}
			continue
		}
		if err := readWorktreeFile(root, dest, name, h); err != nil {
			return result, fmt.Errorf("%s: %w", name, err)
		}
	}
	result.Digest = hex.EncodeToString(h.Sum(nil))
	return result, nil
}

func readWorktreeFile(root *os.Root, dest, name string, digest io.Writer) error {
	info, err := root.Lstat(name)
	if errors.Is(err, os.ErrNotExist) {
		return nil // a tracked file was deleted in the working copy
	}
	if err != nil {
		return err
	}
	output := filepath.Join(dest, filepath.FromSlash(name))
	if dest != "" {
		if err := os.MkdirAll(filepath.Dir(output), 0o700); err != nil {
			return err
		}
	}
	if info.Mode().Type() == os.ModeSymlink {
		link, err := root.Readlink(name)
		if err != nil {
			return err
		}
		normalized := filepath.ToSlash(link)
		if filepath.VolumeName(link) != "" || strings.HasPrefix(normalized, "/") ||
			!fs.ValidPath(path.Join(path.Dir(name), normalized)) {
			return errors.New("symbolic link must point within the working copy")
		}
		// the folder before a ".." may be a link itself, and then the text does not say where the target is
		down := false
		for part := range strings.SplitSeq(normalized, "/") {
			if part == ".." && down {
				return errors.New(`symbolic link with ".." after a folder is not supported in a working copy`)
			}
			down = down || part != ".." && part != "." && part != ""
		}
		fmt.Fprintf(digest, "%q:link:%q\n", name, link)
		if dest != "" {
			return os.Symlink(link, output)
		}
		return nil
	}
	if !info.Mode().IsRegular() {
		return errors.New("expected a regular file or symbolic link in the working copy")
	}
	source, err := root.Open(name)
	if err != nil {
		return err
	}
	defer source.Close()
	fmt.Fprintf(digest, "%q:%o:%d:", name, info.Mode().Perm(), info.Size())
	var dst io.Writer = digest
	var file *os.File
	if dest != "" {
		file, err = os.OpenFile(output, os.O_WRONLY|os.O_CREATE|os.O_EXCL, info.Mode().Perm())
		if err != nil {
			return err
		}
		dst = io.MultiWriter(digest, file)
	}
	n, err := io.Copy(dst, source)
	if file != nil {
		err = errors.Join(err, file.Close())
	}
	if err == nil && n != info.Size() {
		return errors.New("file changed while reading the working copy")
	}
	return err
}

func (e Engine) snapshotWorktree(ctx context.Context, dir, dest string, expected WorktreeVersion) error {
	actual, err := e.readWorktree(ctx, dir, dest)
	if err != nil {
		return err
	}
	if actual != expected {
		return errors.New("working copy changed during preparation; run up again")
	}
	if _, err := e.worktreeGit(ctx, dest, "init", "--quiet"); err != nil {
		return err
	}
	if _, err := e.worktreeGit(ctx, dest, "fetch", "--quiet", "--no-tags", "--", filepath.ToSlash(dir), "HEAD"); err != nil {
		return errors.New("could not copy HEAD from the local working copy")
	}
	out, err := e.worktreeGit(ctx, dest, "rev-parse", "--verify", "FETCH_HEAD^{commit}")
	if err != nil || strings.TrimSpace(string(out)) != expected.Commit {
		return errors.New("working copy HEAD changed during preparation; run up again")
	}
	if expected.Branch == "HEAD" {
		_, err = e.worktreeGit(ctx, dest, "update-ref", "--no-deref", "HEAD", expected.Commit)
	} else {
		_, err = e.worktreeGit(ctx, dest, "symbolic-ref", "HEAD", "refs/heads/"+expected.Branch)
	}
	if err != nil {
		return err
	}
	// Populate the index and HEAD so build tools can read Git metadata.
	// The files already contain the selected working copy exactly.
	_, err = e.worktreeGit(ctx, dest, "reset", "--mixed", "--no-refresh", "--quiet", expected.Commit)
	return err
}
