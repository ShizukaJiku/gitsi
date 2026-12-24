// Package gitx wraps the system's git.exe. The Runner can be replaced in tests.
package gitx

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/ShizukaJiku/gitsi/internal/fault"
	"github.com/ShizukaJiku/gitsi/internal/procx"
)

// Runner runs git with arguments in a directory and returns stdout, stderr and the error.
type Runner func(ctx context.Context, dir string, args ...string) (stdout, stderr string, err error)

func gitCommand(ctx context.Context, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "git", args...)
	if cmd.Err != nil {
		cmd.Err = fmt.Errorf("Git is required on this machine for repository operations: %w", cmd.Err)
	}
	return cmd
}

// locale keeps git's messages in English: some decisions read them ("dubious ownership", "stale info").
var locale = []string{"LC_ALL=C", "LANGUAGE=C"}

// ExecRunner is the real Runner: it runs git.exe.
func ExecRunner(ctx context.Context, dir string, args ...string) (string, string, error) {
	return EnvRunner()(ctx, dir, args...)
}

// EnvRunner is ExecRunner with extra environment variables (e.g. GIT_INDEX_FILE to build a commit without touching the user's
// index).
func EnvRunner(vars ...string) Runner {
	return func(ctx context.Context, dir string, args ...string) (string, string, error) {
		cmd := gitCommand(ctx, args...)
		cmd.Dir = dir
		cmd.Env = append(append(os.Environ(), locale...), vars...)
		var out, errb bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &errb
		err := procx.Background(cmd).Run()
		return out.String(), errb.String(), err
	}
}

// Git operates on a repository (Dir; empty = current directory).
type Git struct {
	Dir string
	Run Runner
}

// New creates a Git that uses the real git.exe.
func New(dir string) *Git { return &Git{Dir: dir, Run: ExecRunner} }

// Out runs git and returns its trimmed stdout. On failure, the error includes stderr.
func (g *Git) Out(ctx context.Context, args ...string) (string, error) {
	out, errOut, err := g.Run(ctx, g.Dir, args...)
	if err != nil {
		if fe := fault.Classify(errOut, fault.Where{}); fe != nil {
			return strings.TrimSpace(out), fe // e.g. the hub's key or host key, when git goes over ssh
		}
		err = fmt.Errorf("git %s: %w", strings.Join(args, " "), err)
		if reason := strings.TrimSpace(errOut); reason != "" {
			err = fmt.Errorf("%s (%w)", reason, err) // the reason first: a table or a log cuts the end
		}
		return strings.TrimSpace(out), err
	}
	return strings.TrimSpace(out), nil
}

// Passthrough runs git showing its output live (for push/clone with progress).
func (g *Git) Passthrough(ctx context.Context, stdout, stderr io.Writer, args ...string) error {
	cmd := gitCommand(ctx, args...)
	cmd.Dir = g.Dir
	cmd.Stdout, cmd.Stderr = stdout, stderr
	if err := procx.Background(cmd).Run(); err != nil {
		return fmt.Errorf("git %s: %w", strings.Join(args, " "), err)
	}
	return nil
}

// CurrentBranch returns the current branch, or "main" when there is none (repo without commits or detached HEAD).
func (g *Git) CurrentBranch(ctx context.Context) string {
	b, err := g.Out(ctx, "branch", "--show-current")
	if err != nil || b == "" {
		return "main"
	}
	return b
}

// Branch returns the current branch, or "" on a detached HEAD (a rebase in progress too).
func (g *Git) Branch(ctx context.Context) string {
	b, _ := g.Out(ctx, "branch", "--show-current")
	return b
}

// HasRemote reports whether a remote with that name exists.
func (g *Git) HasRemote(ctx context.Context, name string) bool {
	_, err := g.Out(ctx, "remote", "get-url", name)
	return err == nil
}

// RemoteURL is the URL of the remote as it was set or, when that one does not start with prefix, as the insteadOf rules of git leave
// it: a clone made on a machine that was the hub names a folder there, and reaches the hub of now through such a rule.
func (g *Git) RemoteURL(ctx context.Context, name, prefix string) (string, error) {
	url, err := g.Out(ctx, "config", "--get", "remote."+name+".url")
	if err != nil || strings.HasPrefix(url, prefix) {
		return url, err
	}
	if used, err := g.Out(ctx, "remote", "get-url", name); err == nil && strings.HasPrefix(used, prefix) {
		return used, nil
	}
	return url, nil
}

// SetRemote creates the remote or updates its URL.
func (g *Git) SetRemote(ctx context.Context, name, url string) error {
	if g.HasRemote(ctx, name) {
		_, err := g.Out(ctx, "remote", "set-url", name, url)
		return err
	}
	_, err := g.Out(ctx, "remote", "add", name, url)
	return err
}

// HasCommits reports whether HEAD points to an existing commit.
func (g *Git) HasCommits(ctx context.Context) bool {
	_, err := g.Out(ctx, "rev-parse", "--verify", "--quiet", "HEAD")
	return err == nil
}

// HasRef reports whether the reference exists (e.g. refs/remotes/hub/main).
func (g *Git) HasRef(ctx context.Context, ref string) bool {
	_, err := g.Out(ctx, "rev-parse", "--verify", "--quiet", ref)
	return err == nil
}

// AheadBehind counts the commits of HEAD that remote/branch lacks (ahead) and the other way round (behind), against the last fetch;
// ok is false when the remote lacks the branch.
func (g *Git) AheadBehind(ctx context.Context, branch, remote string) (ahead, behind int, ok bool) {
	ref := "refs/remotes/" + remote + "/" + branch
	if !g.HasRef(ctx, ref) {
		return 0, 0, false
	}
	out, err := g.Out(ctx, "rev-list", "--left-right", "--count", "HEAD..."+ref)
	if err != nil {
		return 0, 0, false
	}
	if _, err := fmt.Sscanf(strings.Join(strings.Fields(out), " "), "%d %d", &ahead, &behind); err != nil {
		return 0, 0, false
	}
	return ahead, behind, true
}

// Root returns the root of the repository that contains Dir.
func (g *Git) Root(ctx context.Context) (string, error) {
	return g.Out(ctx, "rev-parse", "--show-toplevel")
}

// RemoteBranches returns the remote branches (without the HEAD -> line).
func (g *Git) RemoteBranches(ctx context.Context) ([]string, error) {
	out, err := g.Out(ctx, "branch", "-r")
	if err != nil {
		return nil, err
	}
	var res []string
	for _, l := range strings.Split(out, "\n") {
		l = strings.TrimSpace(l)
		if l != "" && !strings.Contains(l, "->") {
			res = append(res, l)
		}
	}
	return res, nil
}

// Unlock removes the lock files that a git killed halfway left in the clone at dir, which would make every later git fail there.
// Only for a clone that belongs to gitsi, while the caller holds gitsi's own lock on it: no other git can be running in it.
func Unlock(dir string) {
	for _, name := range []string{"index.lock", "HEAD.lock", "config.lock", "packed-refs.lock", "shallow.lock"} {
		_ = os.Remove(filepath.Join(dir, ".git", name))
	}
	_ = filepath.WalkDir(filepath.Join(dir, ".git", "refs"), func(path string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && strings.HasSuffix(path, ".lock") { // git allows no ref with that name
			_ = os.Remove(path)
		}
		return nil
	})
}
