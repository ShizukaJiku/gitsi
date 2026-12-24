package devstack

import (
	"bytes"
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

var (
	errWritten   = errors.New("a container wrote here")
	errNoArchive = errors.New("the archive of this revision is not kept")
)

// writtenSince says whether a project snapshot has something that its archive does not: a container wrote it there, and it is nowhere
// else. That is told once, and remembered in <digest>.written. When it cannot be known it counts as written, until the next time.
func (e Engine) writtenSince(dir, digest string) bool {
	mark, root := filepath.Join(dir, digest+writtenMark), filepath.Join(dir, "snapshots", digest)
	if _, err := os.Stat(mark); err == nil {
		return true
	}
	err := comparedToArchive(root, filepath.Join(dir, digest+".tar.gz"))
	why := ""
	switch {
	case errors.Is(err, errWritten):
		why = "a container wrote in it"
	case errors.Is(err, errNoArchive): // installed by 5.3 or earlier
		why = "a container may have written in it, and there is no copy to compare it with"
	}
	if why != "" {
		_ = os.WriteFile(mark, nil, 0o600)
		e.report("Kept " + filepath.ToSlash(root) + ", an older revision of the project: " + why + ". gitsi does not delete it: do so when you do not need that data")
	}
	return err != nil
}

// comparedToArchive returns errWritten when root has a file that archived, which it was unpacked from, does not have like that.
func comparedToArchive(root, archived string) error {
	if entries, err := os.ReadDir(root); err == nil && len(entries) == 0 {
		return nil
	}
	pristine, err := os.MkdirTemp("", "gitsi-snapshot-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(pristine)
	f, err := os.Open(archived)
	if errors.Is(err, fs.ErrNotExist) {
		return errNoArchive
	} else if err != nil {
		return err
	}
	defer f.Close()
	if err := archive.UnpackGzip(f, pristine, mailbox.DefaultMaxSize); err != nil {
		return err
	}
	return filepath.WalkDir(root, func(path string, entry fs.DirEntry, unread error) error {
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		shipped, err := os.Stat(filepath.Join(pristine, rel))
		if errors.Is(err, fs.ErrNotExist) && (unread != nil || !entry.IsDir()) { // also a folder that only the container can read
			return errWritten
		}
		if unread != nil || entry.IsDir() {
			return unread
		}
		if err != nil {
			return err
		}
		now, err := entry.Info()
		if err != nil {
			return err
		}
		if !now.Mode().IsRegular() || now.Size() != shipped.Size() {
			return errWritten
		}
		was, err := os.ReadFile(filepath.Join(pristine, rel))
		if err != nil {
			return err
		}
		is, err := os.ReadFile(path)
		if err == nil && !bytes.Equal(was, is) {
			err = errWritten
		}
		return err
	})
}

const writtenMark = ".written"

func removeSnapshot(dir, digest string) {
	if os.RemoveAll(filepath.Join(dir, "snapshots", digest)) != nil {
		return // something holds a file: the archive tells next time that what is left is the project's
	}
	_ = os.Remove(filepath.Join(dir, digest+".tar.gz"))
	_ = os.Remove(filepath.Join(dir, digest+writtenMark))
}

func (e Engine) pruneSnapshots(ctx context.Context) {
	dirs := []string{e.Work, registrationDir(e.Work)}
	mounts, _ := os.ReadDir(filepath.Join(e.Work, "mounts"))
	for _, dir := range dirs {
		marks, _ := filepath.Glob(filepath.Join(dir, "*"+writtenMark))
		for _, mark := range marks { // someone deleted that revision
			digest := strings.TrimSuffix(filepath.Base(mark), writtenMark)
			if _, err := os.Stat(filepath.Join(dir, "snapshots", digest)); os.IsNotExist(err) && projectDigest.MatchString(digest) {
				removeSnapshot(dir, digest)
			}
		}
	}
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
			if !strings.Contains(used.String(), digest) && !e.writtenSince(dir, digest) {
				removeSnapshot(dir, digest)
			}
		}
	}
}
