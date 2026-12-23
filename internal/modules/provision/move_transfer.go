package provision

import (
	"archive/tar"
	"cmp"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/ShizukaJiku/gitsi/internal/bridge"
	"github.com/ShizukaJiku/gitsi/internal/devstack"
	"github.com/ShizukaJiku/gitsi/internal/gitx"
	hubserver "github.com/ShizukaJiku/gitsi/internal/hub"
	"github.com/ShizukaJiku/gitsi/internal/hubclient"
	"github.com/ShizukaJiku/gitsi/internal/mailbox"
	"github.com/ShizukaJiku/gitsi/internal/module"
	"github.com/ShizukaJiku/gitsi/internal/progress"
	"github.com/ShizukaJiku/gitsi/internal/safe"
)

// pushRepos pushes each repo's refs. A branch that moved on at the new hub stays as it is there, but a reserve only holds a copy: there
// the hub's replaces it. It returns the failures by repo; the check that follows decides whether they matter.
func pushRepos(ctx context.Context, env *module.Env, hub *newHub, h holdings, names []string) map[string]error {
	failed := map[string]error{}
	if len(names) == 0 {
		return failed
	}
	update, stop := env.Progress().Track("Copying repos")
	defer stop()
	local, refs := gitx.New(""), "refs/*:refs/*"
	if hub.reserve {
		refs = "+" + refs
	}
	for i, name := range names {
		if ctx.Err() != nil {
			return failed
		}
		update(fmt.Sprintf("Copying repos: %d of %d, %s", i+1, len(names), name))
		if err := safe.Name("repo name", name); err != nil {
			failed[name] = err
			continue
		}
		bare := filepath.Join(filepath.FromSlash(h.lay.Repos), name+".git")
		branch, err := local.Out(ctx, "-c", "safe.directory=*", "--git-dir", bare, "symbolic-ref", "--short", "HEAD")
		if err != nil || safe.Branch(branch) != nil {
			branch = "main"
		}
		if err := hub.ensureRepo(ctx, env, name, branch); err != nil {
			failed[name] = err
			continue
		}
		if len(h.repos[name]) == 0 {
			continue
		}
		if _, err := hub.git.Out(ctx, "-c", "safe.directory=*", "--git-dir", bare, "push", "--quiet", hub.repoURL(hub.repos, name), refs); err != nil {
			failed[name] = err
		}
	}
	return failed
}

// ensureRepo has the new hub create the repo where it takes the copy, when it lacks it.
func (h *newHub) ensureRepo(ctx context.Context, env *module.Env, name, branch string) error {
	if h.reserve {
		return h.call(ctx, env, moveReadyOp, readyArgs{Create: map[string]string{name: branch}, Term: h.term}, nil)
	}
	return h.call(ctx, env, bridge.EnsureOp, bridge.EnsureArgs{Name: name, Branch: branch}, nil)
}

// sendFiles uploads the missing projects and files as one mailbox item, verified and resumable, and has the new hub place them.
func sendFiles(ctx context.Context, env *module.Env, hub *newHub, h holdings, todo pending) (installResult, error) {
	args := installArgs{Hosts: todo.hosts, Projects: map[string]string{}}
	if hub.reserve {
		args.Hosts, args.Mailbox, args.Term = h.hosts, &env.Config.Mailbox, hub.term
	}
	var res installResult
	if len(todo.projects)+len(todo.files) > 0 {
		f, err := os.CreateTemp("", "gitsi-move-*.tar.gz")
		if err != nil {
			return res, err
		}
		defer os.Remove(f.Name()) // it carries private values
		defer f.Close()
		if err := packMove(f, h, todo); err != nil {
			return res, err
		}
		n, err := f.Seek(0, io.SeekEnd)
		if err != nil {
			return res, err
		}
		item, err := mailbox.NewItem(mailbox.Dir, moveItem, f, n)
		if err != nil {
			return res, err
		}
		item.Enc = mailbox.EncGzip
		conn, err := hubclient.Dial(ctx, hub.Transport, mailbox.CapDrop, hubserver.ReserveCap)
		if err != nil {
			return res, err
		}
		defer conn.Close()
		client := mailbox.NewClient(conn.RW)
		client.Abort = func() { conn.Close() }
		stored, err := client.Put(ctx, item, f, env.Progress().Transfer("Projects and files", n, "verifying on the new hub"))
		if err != nil {
			return res, err
		}
		args.Item = stored.ID
		for _, p := range todo.projects {
			args.Projects[p.Name] = p.Digest
		}
	}
	defer env.Progress().Phase("Placing the files on the new hub")()
	err := hub.call(ctx, env, moveInstallOp, args, &res)
	return res, err
}

// moveLimit is what the new hub unpacks at most. A variable for tests.
var moveLimit int64 = mailbox.DefaultMaxSize

// fits refuses, before anything is packed or sent, more content than the new hub takes.
func (h holdings) fits(todo pending) error {
	var total int64
	for _, p := range todo.projects {
		if info, err := os.Stat(p.Archive); err == nil {
			total += info.Size()
		}
	}
	for _, name := range todo.files {
		total += h.files[name].size
	}
	if total <= moveLimit {
		return nil
	}
	var folders []devstack.MovedFolder
	for _, p := range h.projects {
		folders = append(folders, p.Folders...)
	}
	slices.SortFunc(folders, func(a, b devstack.MovedFolder) int { return cmp.Compare(b.Bytes, a.Bytes) })
	var largest strings.Builder
	for _, f := range folders[:min(len(folders), 5)] {
		fmt.Fprintf(&largest, "\n  %s  %s  (%s)", f.Key, f.Path, progress.Bytes(f.Bytes))
	}
	return fmt.Errorf("what there is to copy takes %s, over the limit of %s: copy the large folders yourself and take them out of the private values%s",
		progress.Bytes(total), progress.Bytes(moveLimit), largest.String())
}

// packMove writes projects/<name>.tar.gz and files/<name>. Without dates, the same content is the same item: a cut upload resumes.
func packMove(w io.Writer, h holdings, todo pending) error {
	z, err := gzip.NewWriterLevel(w, gzip.BestSpeed)
	if err != nil {
		return err
	}
	t := tar.NewWriter(z)
	add := func(name string, f movedFile) error {
		header := &tar.Header{Name: name, Size: f.size, Mode: 0o600, Typeflag: tar.TypeReg}
		if f.path == "" {
			if err := t.WriteHeader(header); err != nil {
				return err
			}
			_, err := t.Write(f.data)
			return err
		}
		src, err := os.Open(f.path)
		if err != nil {
			return err
		}
		defer src.Close()
		info, err := src.Stat()
		if err != nil {
			return err
		}
		header.Size = info.Size()
		if err := t.WriteHeader(header); err != nil {
			return err
		}
		_, err = io.CopyN(t, src, info.Size())
		return err
	}
	for _, p := range todo.projects {
		if err := add("projects/"+p.Name+".tar.gz", movedFile{path: p.Archive}); err != nil {
			return err
		}
	}
	for _, name := range todo.files {
		if err := add("files/"+name, h.files[name]); err != nil {
			return err
		}
	}
	return errors.Join(t.Close(), z.Close())
}
