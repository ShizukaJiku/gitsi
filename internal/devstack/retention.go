package devstack

import (
	"cmp"
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/archive"
	"github.com/ShizukaJiku/gitsi/internal/mailbox"
)

// keptSnapshots is the number of newest project snapshots kept even when nothing refers to them: the current and the previous.
const keptSnapshots = 2

// prune removes the build checkouts, project snapshots and mounted copies that neither the applied selection nor undo needs. It is best
// effort: what cannot be removed now is tried again after the next change.
func (e Engine) prune(ctx context.Context, s State) {
	if s.Applied == nil {
		return
	}
	e.pruneCheckouts(s)
	e.prunePatches()
	e.pruneSnapshots(ctx)
}

func (e Engine) pruneCheckouts(s State) {
	keep := map[string]bool{}
	for _, item := range s.Applied.Components {
		if item.Repo == "" {
			continue
		}
		keep[item.Repo+"/"+s.Applied.ServiceSource(item).Commit] = true
		keep[item.Repo+"/"+s.Applied.Revisions[item.Repo]] = true
		if before, ok := s.previous[item.Name]; ok {
			keep[item.Repo+"/"+before.Version.Commit] = true
		}
	}
	root := filepath.Join(e.Work, "checkouts")
	repos, _ := os.ReadDir(root)
	for _, repo := range repos {
		commits, _ := os.ReadDir(filepath.Join(root, repo.Name()))
		for _, commit := range commits {
			if commitPattern.MatchString(commit.Name()) && !keep[repo.Name()+"/"+commit.Name()] {
				_ = os.RemoveAll(filepath.Join(root, repo.Name(), commit.Name()))
			}
		}
	}
}

// oldSnapshots lists the digests under dir/snapshots other than the newest ones.
func oldSnapshots(dir string) []string {
	entries, _ := os.ReadDir(filepath.Join(dir, "snapshots"))
	modified := map[string]time.Time{}
	var digests []string
	for _, entry := range entries {
		if info, err := entry.Info(); err == nil && entry.IsDir() && projectDigest.MatchString(entry.Name()) {
			modified[entry.Name()] = info.ModTime()
			digests = append(digests, entry.Name())
		}
	}
	slices.SortFunc(digests, func(a, b string) int { return cmp.Compare(modified[b].UnixNano(), modified[a].UnixNano()) })
	return digests[min(keptSnapshots, len(digests)):]
}

// writtenSince says whether a project snapshot has something that its archive does not: a container wrote it there, and it is nowhere
// else. What cannot be told apart counts as written.
func writtenSince(dir, digest string) bool {
	pristine, err := os.MkdirTemp("", "gitsi-snapshot-")
	if err != nil {
		return true
	}
	defer os.RemoveAll(pristine)
	if f, err := os.Open(filepath.Join(dir, digest+".tar.gz")); err == nil {
		_ = archive.UnpackGzip(f, pristine, mailbox.DefaultMaxSize) // cut short, what is missing counts as written
		f.Close()
	}
	shipped, root := treeFiles(pristine), filepath.Join(dir, "snapshots", digest)
	now := treeFiles(root)
	return filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		if sum := now[filepath.ToSlash(rel)]; sum == "" || sum != shipped[filepath.ToSlash(rel)] {
			return errors.New("written")
		}
		return nil
	}) != nil
}

func removeSnapshot(dir, digest string) {
	_ = os.RemoveAll(filepath.Join(dir, "snapshots", digest))
	_ = os.Remove(filepath.Join(dir, digest+".tar.gz"))
}

func (e Engine) pruneSnapshots(ctx context.Context) {
	dirs := []string{e.Work, registrationDir(e.Work)}
	mounts, _ := os.ReadDir(filepath.Join(e.Work, "mounts"))
	if len(oldSnapshots(dirs[0]))+len(oldSnapshots(dirs[1]))+len(mounts) == 0 {
		return
	}
	// Running containers bind-mount files from the snapshot they were created from, possibly several revisions ago.
	ids, err := e.Run(ctx, e.Work, nil, nil, append(e.docker(), "ps", "-aq")...)
	if err != nil {
		return
	}
	var used strings.Builder
	if containers := strings.Fields(string(ids)); len(containers) > 0 {
		args := append(e.docker(), "inspect", "--format", "{{json .Config.Labels}} {{json .Mounts}}")
		out, err := e.Run(ctx, e.Work, nil, nil, append(args, containers...)...)
		if err != nil {
			return
		}
		used.Write(out)
	}
	files, _ := os.ReadDir(e.Work)
	for _, file := range files {
		if strings.HasPrefix(file.Name(), "effective-") {
			models, _ := os.ReadDir(filepath.Join(e.Work, file.Name()))
			for _, model := range models {
				data, err := os.ReadFile(filepath.Join(e.Work, file.Name(), model.Name()))
				if err != nil {
					return
				}
				used.Write(data)
			}
		}
	}
	for _, name := range []string{"state.json", filepath.Join("registry", registrationFile)} {
		data, err := readOptional(filepath.Join(e.Work, name))
		if err != nil {
			return
		}
		used.Write(data)
	}
	used.WriteString(e.Source)
	for _, mount := range mounts {
		if !strings.Contains(used.String(), mount.Name()) {
			_ = os.RemoveAll(filepath.Join(e.Work, "mounts", mount.Name()))
		}
	}
	for _, dir := range dirs {
		for _, digest := range oldSnapshots(dir) {
			if !strings.Contains(used.String(), digest) && !writtenSince(dir, digest) {
				removeSnapshot(dir, digest)
			}
		}
	}
}
