package watch

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/fsx"
	"github.com/ShizukaJiku/gitsi/internal/install"
	"github.com/ShizukaJiku/gitsi/internal/mailbox"
	"github.com/ShizukaJiku/gitsi/internal/procx"
)

// FSSource is the hub's real state: the published binary, the mailbox's outbox, the jobs folder and the bridge repos.
type FSSource struct {
	BinaryPath string
	Mailbox    *mailbox.Store
	JobsDir    string
	ReposDir   string

	mu      sync.Mutex
	binSize int64
	binMod  time.Time
	binSHA  string
	binVer  string
	tables  map[string]tableHeads // of the repos in git's reftable format, by folder
}

// tableHeads are the tips read from a reftable repo while its list of tables was List: each change writes another list.
type tableHeads struct {
	List  string
	Heads map[string]string
}

// reftable returns the tips of a repo in git's reftable format, and whether it is one. git reads them, only when they changed.
func (s *FSSource) reftable(dir string) (map[string]string, bool, error) {
	list, err := os.ReadFile(filepath.Join(dir, "reftable", "tables.list"))
	if err != nil {
		return nil, false, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	known, ok := s.tables[dir]
	if ok && known.List == string(list) {
		return known.Heads, true, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	out, err := procx.Background(exec.CommandContext(ctx, "git", "-c", "safe.directory=*", "--git-dir", dir, "for-each-ref", "--format=%(objectname) %(refname:lstrip=2)", "refs/heads")).Output()
	if err != nil {
		if !ok && ctx.Err() != nil { // a busy hub: without them, every branch would be news the next time
			return nil, true, fmt.Errorf("git did not list the branches of %s in time", filepath.Base(dir))
		}
		return known.Heads, true, nil // tried again on the next query
	}
	heads := map[string]string{}
	for line := range strings.Lines(string(out)) {
		commit, branch, _ := strings.Cut(strings.TrimSpace(line), " ")
		heads[branch] = commit
	}
	if s.tables == nil {
		s.tables = map[string]tableHeads{}
	}
	s.tables[dir] = tableHeads{string(list), heads}
	return heads, true, nil
}

// Binary returns the published binary's hash and version. It only recomputes them when the size or the date change (it is queried
// every few seconds).
func (s *FSSource) Binary() (string, string, error) {
	st, err := os.Stat(s.BinaryPath)
	if err != nil {
		return "", "", err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.binSHA != "" && st.Size() == s.binSize && st.ModTime().Equal(s.binMod) {
		return s.binSHA, s.binVer, nil
	}
	sha, err := install.FileSHA256(s.BinaryPath)
	if err != nil {
		return "", "", err // e.g. halfway through being published: retried on the next query
	}
	s.binSize, s.binMod, s.binSHA, s.binVer = st.Size(), st.ModTime(), sha, binaryVersion(s.BinaryPath)
	return s.binSHA, s.binVer, nil
}

// binaryVersion asks the published binary for its version (it is the hub's own gitsi). When it does not answer, it stays empty.
func binaryVersion(path string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := procx.Background(exec.CommandContext(ctx, path, "version")).Output()
	if err != nil {
		return ""
	}
	line := strings.TrimSpace(strings.SplitN(string(out), "\n", 2)[0])
	return strings.TrimPrefix(line, "gitsi ")
}

// Outbox lists the mailbox's outbox.
func (s *FSSource) Outbox() ([]OutboxItem, error) {
	items, err := s.Mailbox.List(mailbox.Outbox)
	if err != nil {
		return nil, err
	}
	if _, err := os.Stat(filepath.Join(s.Mailbox.Root, string(mailbox.Outbox))); err != nil {
		return nil, nil
	}
	out := make([]OutboxItem, 0, len(items))
	for _, it := range items {
		out = append(out, OutboxItem{ID: it.ID, Kind: string(it.Kind), Name: it.Name, Size: it.Size, From: it.From, To: it.To, TakenBy: it.TakenBy})
	}
	return out, nil
}

// FinishedJobs returns the jobs with an 'exit' file (finished) and their code.
func (s *FSSource) FinishedJobs() (map[string]string, error) {
	entries, err := os.ReadDir(s.JobsDir)
	if os.IsNotExist(err) {
		return map[string]string{}, nil
	}
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		exit := filepath.Join(s.JobsDir, e.Name(), "exit")
		b, err := os.ReadFile(exit)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			b, err = fsx.ReadFileRetry(exit) // in use
		}
		if err != nil {
			continue // running (or lost): nothing to notify yet
		}
		if code := strings.TrimSpace(strings.TrimPrefix(string(b), string(rune(0xFEFF)))); exitRe.MatchString(code) { // PowerShell may prepend a BOM
			out[e.Name()] = code
		} // otherwise halfway through being written: seen on the next query
	}
	return out, nil
}

// Heads reads the branch tips of each bare bridge repo (<repos>/<name>.git) straight from its ref files: it is queried every few
// seconds and there is no need to start git for that. Loose refs (refs/heads/...) win over packed-refs.
func (s *FSSource) Heads() (map[string]string, error) {
	out := map[string]string{}
	if s.ReposDir == "" {
		return out, nil
	}
	repos, err := os.ReadDir(s.ReposDir)
	if os.IsNotExist(err) {
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	for _, r := range repos {
		if !r.IsDir() || !strings.HasSuffix(r.Name(), ".git") {
			continue
		}
		name := strings.TrimSuffix(r.Name(), ".git")
		dir := filepath.Join(s.ReposDir, r.Name())
		if heads, ok, err := s.reftable(dir); err != nil {
			return nil, err
		} else if ok {
			for branch, commit := range heads {
				if validHead(name, branch, commit) {
					out[HeadKey(name, branch)] = commit
				}
			}
			continue
		}
		heads := map[string]string{}
		root := filepath.Join(dir, "refs", "heads")
		_ = filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return nil
			}
			b, err := os.ReadFile(p)
			if errors.Is(err, fs.ErrNotExist) {
				return nil // just packed
			}
			rel, _ := filepath.Rel(root, p)
			heads[filepath.ToSlash(rel)] = strings.TrimSpace(string(b)) // empty when it cannot be read now: the packed one is older
			return nil
		})
		// after the loose ones: git packs a branch before it deletes its file
		if b, err := os.ReadFile(filepath.Join(dir, "packed-refs")); err == nil {
			for _, l := range strings.Split(string(b), "\n") {
				commit, ref, _ := strings.Cut(strings.TrimSpace(l), " ")
				if branch, ok := strings.CutPrefix(ref, "refs/heads/"); ok {
					if _, loose := heads[branch]; !loose {
						heads[branch] = commit
					}
				}
			}
		}
		for branch, commit := range heads {
			if validHead(name, branch, commit) {
				out[HeadKey(name, branch)] = commit
			}
		}
	}
	return out, nil
}
