package devstack

import (
	"archive/tar"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/ShizukaJiku/gitsi/internal/archive"
	"github.com/ShizukaJiku/gitsi/internal/fsx"
	"github.com/ShizukaJiku/gitsi/internal/mailbox"
	"github.com/ShizukaJiku/gitsi/internal/safe"
)

// Bundle streams only declared public project files and the manifest in a reproducible archive.
func Bundle(filename string, manifest Manifest, out io.Writer) error {
	z := gzip.NewWriter(out)
	t := tar.NewWriter(z)
	root, err := os.OpenRoot(filepath.Dir(filename))
	if err != nil {
		return err
	}
	defer root.Close()
	fragments, err := Fragments(filename)
	if err != nil {
		return err
	}
	paths := slices.Concat([]string{filepath.Base(filename)}, fragments, manifest.ProjectFiles())
	private := map[string]bool{}
	for _, env := range manifest.Environments {
		if env.Private != "" {
			private[strings.ToLower(env.Private)] = true
		}
	}
	written := map[string]bool{}
	for _, path := range paths {
		for parent := filepath.Dir(path); parent != "."; parent = filepath.Dir(parent) {
			info, err := root.Lstat(parent)
			if err != nil {
				return manifest.missingFile(path, err)
			}
			if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
				return fmt.Errorf("%s: project file ancestors must be regular directories", parent)
			}
		}
		err := fs.WalkDir(root.FS(), path, func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if private[strings.ToLower(path)] { // on Windows another case names the same file
				return fmt.Errorf("private values file %s cannot be bundled", path)
			}
			name := path
			if path == filepath.Base(filename) {
				name = "devstack.yml"
			}
			if written[name] {
				return nil
			}
			written[name] = true
			if err := safe.FileName(entry.Name()); err != nil {
				return err
			}
			if entry.IsDir() {
				return t.WriteHeader(&tar.Header{Name: name + "/", Mode: 0o755, Typeflag: tar.TypeDir})
			}
			if !entry.Type().IsRegular() {
				return fmt.Errorf("%s: project files must be regular files", path)
			}
			file, err := root.Open(path)
			if err != nil {
				return err
			}
			defer file.Close()
			info, err := file.Stat()
			if err != nil {
				return err
			}
			if err := t.WriteHeader(&tar.Header{Name: name, Size: info.Size(), Mode: int64(info.Mode().Perm()), Typeflag: tar.TypeReg}); err != nil {
				return err
			}
			_, err = io.CopyN(t, file, info.Size())
			return err
		})
		if err != nil {
			return manifest.missingFile(path, err)
		}
	}
	return errors.Join(t.Close(), z.Close())
}

// missingFile says which part of the manifest names the project file that could not be read.
func (m Manifest) missingFile(path string, err error) error {
	if !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("bundle %s: %w", path, err)
	}
	var users []string
	for _, name := range sortedKeys(m.Compose) {
		if g := m.Compose[name]; slices.Contains(slices.Concat(g.Files, g.Values), path) {
			users = append(users, "compose "+name)
		}
	}
	for _, name := range sortedKeys(m.Environments) {
		env := m.Environments[name]
		if slices.Contains(slices.Concat(append(slices.Collect(maps.Values(env.Overrides)), env.Values)...), path) {
			users = append(users, "environment "+name)
		}
	}
	for _, name := range sortedKeys(m.Components) {
		if c := m.Components[name]; c.Build != nil && slices.Contains(c.Build.projectInputs(), path) {
			users = append(users, "component "+name)
		}
	}
	if slices.Contains(m.Files, path) {
		users = append(users, "files")
	}
	if m.Routing != nil && m.Routing.GatewayCompose != nil && m.Routing.GatewayCompose.File == path {
		users = append(users, "routing.gateway_compose")
	}
	if len(users) == 0 {
		return fmt.Errorf("bundle %s: %w", path, err)
	}
	return fmt.Errorf("project file %s, which the manifest names in %s: %w", path, strings.Join(users, ", "), err)
}

// InstallBundle verifies the Gitsi mailbox item before making its immutable snapshot available.
func InstallBundle(work string, store *mailbox.Store, id string) (string, error) {
	f, it, err := store.Open(mailbox.Inbox, id)
	if err != nil {
		return "", err
	}
	defer f.Close()
	if it.Kind != mailbox.Dir || it.Enc != mailbox.EncGzip || it.Name != "devstack-project" {
		return "", errors.New("mailbox item is not a devstack project")
	}
	if dest, err := installedProject(work, it.SHA256); err == nil {
		return dest, nil
	}
	if err := mailbox.Verify(it, f); err != nil {
		return "", err
	}
	dest, err := unpackProject(work, it.SHA256, f)
	if err != nil {
		return "", err
	}
	// kept beside it, as a registered project's: it tells later what a container wrote there
	kept := filepath.Join(work, it.SHA256+".tar.gz")
	if _, err := os.Stat(kept); err == nil {
		return dest, nil
	}
	if _, err := f.Seek(0, 0); err != nil {
		return "", err
	}
	raw, err := io.ReadAll(f)
	if err != nil {
		return "", err
	}
	return dest, fsx.WriteFileAtomic(kept, raw, 0o600)
}

func installedProject(work, digest string) (string, error) {
	dest := filepath.Join(work, "snapshots", digest)
	_, err := os.Stat(filepath.Join(dest, "devstack.yml"))
	return dest, err
}

func unpackProject(work, digest string, f io.ReadSeeker) (string, error) {
	if dest, err := installedProject(work, digest); err == nil {
		return dest, nil
	}
	snapshots := filepath.Join(work, "snapshots")
	dest := filepath.Join(snapshots, digest)
	if err := os.MkdirAll(snapshots, 0o700); err != nil {
		return "", err
	}
	tmp, err := os.MkdirTemp(snapshots, ".unpack-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp)
	if _, err := f.Seek(0, 0); err != nil {
		return "", err
	}
	if err := archive.UnpackGzip(f, tmp, mailbox.DefaultMaxSize); err != nil {
		return "", err
	}
	if _, err := os.Stat(filepath.Join(tmp, "devstack.yml")); err != nil {
		return "", err
	}
	if err := os.Rename(tmp, dest); err != nil {
		if _, exists := os.Stat(filepath.Join(dest, "devstack.yml")); exists != nil {
			return "", err
		}
	}
	return dest, nil
}

// PlanBundle opens a transient upload separately from the project's snapshots.
// The caller must release it once validation has finished.
func PlanBundle(store *mailbox.Store, id string) (string, func(), error) {
	f, it, err := store.Open(mailbox.Inbox, id)
	if err != nil {
		return "", nil, err
	}
	defer f.Close()
	if it.Kind != mailbox.Dir || it.Enc != mailbox.EncGzip || !strings.HasPrefix(it.Name, "devstack-plan-") {
		return "", nil, errors.New("mailbox item is not a devstack plan")
	}
	defer func() {
		_ = f.Close()
		_ = store.Remove(mailbox.Inbox, id)
	}()
	if err := mailbox.Verify(it, f); err != nil {
		return "", nil, err
	}
	dir, err := os.MkdirTemp("", "gitsi-devstack-plan-")
	if err != nil {
		return "", nil, err
	}
	release := func() { _ = os.RemoveAll(dir) }
	if _, err := f.Seek(0, 0); err != nil {
		release()
		return "", nil, err
	}
	if err := archive.UnpackGzip(f, dir, mailbox.DefaultMaxSize); err != nil {
		release()
		return "", nil, err
	}
	return dir, release, nil
}
