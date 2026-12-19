package devstack

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/ShizukaJiku/gitsi/internal/fsx"
	"github.com/ShizukaJiku/gitsi/internal/mailbox"
)

const registrationFile = "registered"

var projectDigest = regexp.MustCompile("^[0-9a-f]{64}$")

// Registration identifies an immutable, public revision of a named hub project.
type Registration struct {
	Digest  string `json:"sha256"`
	Archive string `json:"archive,omitempty"`
	// Unchanged is set by RegisterProject when the revision was already the registered one.
	Unchanged bool `json:"unchanged,omitempty"`
	// Source compares the registered revision with the hub folder it was registered from: current, stale or unknown (the folder
	// is gone or unreadable). The folder's path stays on the hub.
	Source string `json:"source,omitempty"`
}

const sourceFile = "source"

func registrationDir(work string) string { return filepath.Join(work, "registry") }

// RegisterProject saves the public archive and publishes its revision after installing it.
func RegisterProject(work, filename string, manifest Manifest) (Registration, error) {
	release, err := lock(work)
	if err != nil {
		return Registration{}, err
	}
	defer release()
	dir := registrationDir(work)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return Registration{}, err
	}
	f, err := os.CreateTemp(dir, ".register-")
	if err != nil {
		return Registration{}, err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	if err := Bundle(filename, manifest, f); err != nil {
		return Registration{}, err
	}
	digest, err := archiveDigest(f)
	if err != nil {
		return Registration{}, err
	}
	if _, err := unpackProject(dir, digest, f); err != nil {
		return Registration{}, err
	}
	if err := f.Close(); err != nil {
		return Registration{}, err
	}
	info := Registration{Digest: digest, Archive: filepath.Join(dir, digest+".tar.gz")}
	if _, err := os.Stat(info.Archive); errors.Is(err, os.ErrNotExist) {
		if err := os.Rename(f.Name(), info.Archive); err != nil {
			return Registration{}, err
		}
	} else if err != nil {
		return Registration{}, err
	}
	previous, _ := os.ReadFile(filepath.Join(dir, registrationFile))
	info.Unchanged = strings.TrimSpace(string(previous)) == digest
	if err := fsx.WriteFileAtomic(filepath.Join(dir, sourceFile), []byte(filename+"\n"), 0o600); err != nil {
		return Registration{}, err
	}
	if err := fsx.WriteFileAtomic(filepath.Join(dir, registrationFile), []byte(digest+"\n"), 0o600); err != nil {
		return Registration{}, err
	}
	return info, nil
}

// RegisteredProject resolves the current revision or a revision previously registered on this hub.
func RegisteredProject(work, digest string) (Registration, string, error) {
	dir := registrationDir(work)
	if digest == "" {
		raw, err := os.ReadFile(filepath.Join(dir, registrationFile))
		if err != nil {
			return Registration{}, "", err
		}
		digest = strings.TrimSpace(string(raw))
	}
	if !projectDigest.MatchString(digest) {
		return Registration{}, "", errors.New("invalid registered project revision")
	}
	info := Registration{Digest: digest, Archive: filepath.Join(dir, digest+".tar.gz")}
	if _, err := os.Stat(info.Archive); err != nil {
		return Registration{}, "", err
	}
	dir, err := installedProject(dir, digest)
	return info, dir, err
}

// CachedProject checks for a public revision already installed on the edge.
func CachedProject(work, digest string) (string, error) {
	if !projectDigest.MatchString(digest) {
		return "", errors.New("invalid registered project revision")
	}
	return installedProject(registrationDir(work), digest)
}

// CacheProject verifies the archive received through SSH before making it available to the edge.
func CacheProject(work, digest, filename string) (string, error) {
	f, err := os.Open(filename)
	if err != nil {
		return "", err
	}
	defer f.Close()
	actual, err := archiveDigest(f)
	if err != nil {
		return "", err
	}
	if actual != digest {
		return "", errors.New("registered project archive has a different SHA-256")
	}
	dir, err := unpackProject(registrationDir(work), actual, f)
	if err == nil {
		for _, digest := range oldSnapshots(registrationDir(work)) {
			if digest != actual {
				removeSnapshot(registrationDir(work), digest)
			}
		}
	}
	return dir, err
}

// archiveLimit is the largest registered project archive accepted. A variable for tests.
var archiveLimit = mailbox.DefaultMaxSize

func archiveDigest(f *os.File) (string, error) {
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return "", err
	}
	sum := sha256.New()
	n, err := io.Copy(sum, io.LimitReader(f, archiveLimit+1))
	if err != nil {
		return "", err
	}
	if n > archiveLimit {
		return "", fmt.Errorf("registered project archive exceeds the limit of %d bytes", archiveLimit)
	}
	return hex.EncodeToString(sum.Sum(nil)), nil
}

// SourceState tells whether the folder the current revision was registered from still matches it: "current", "stale" (a
// registered file changed or vanished, or a fragment was added) or "unknown" (it was never recorded or cannot be read, for
// example because the folder moved). It reads files only: no Docker, nothing is registered. A file added inside a listed
// directory is not noticed (shortcut: upgrade by re-reading the manifest if that bites).
func SourceState(work string) string {
	dir := registrationDir(work)
	raw, err := os.ReadFile(filepath.Join(dir, sourceFile))
	if err != nil {
		return "unknown"
	}
	source := strings.TrimSpace(string(raw))
	if _, err := os.Stat(source); err != nil {
		return "unknown" // the folder moved or is unreachable: it cannot be compared
	}
	digest, err := os.ReadFile(filepath.Join(dir, registrationFile))
	if err != nil {
		return "unknown"
	}
	f, err := os.Open(filepath.Join(dir, strings.TrimSpace(string(digest))+".tar.gz"))
	if err != nil {
		return "unknown"
	}
	defer f.Close()
	z, err := gzip.NewReader(f)
	if err != nil {
		return "unknown"
	}
	root := filepath.Dir(source)
	inArchive := map[string]bool{}
	t := tar.NewReader(z)
	for {
		h, err := t.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return "unknown"
		}
		inArchive[h.Name] = true
		if h.Typeflag != tar.TypeReg {
			continue
		}
		name := filepath.FromSlash(h.Name)
		if !filepath.IsLocal(name) {
			continue // an entry whose name escapes the archive root (".." or absolute): never open it
		}
		path := filepath.Join(root, name)
		if h.Name == "devstack.yml" {
			path = source
		}
		current, err := os.Open(path)
		if errors.Is(err, os.ErrNotExist) {
			return "stale"
		}
		if err != nil {
			return "unknown"
		}
		a, b := sha256.New(), sha256.New()
		_, errA := io.Copy(a, t)
		_, errB := io.Copy(b, current)
		current.Close()
		if errA != nil || errB != nil {
			return "unknown"
		}
		if !bytes.Equal(a.Sum(nil), b.Sum(nil)) {
			return "stale"
		}
	}
	fragments, err := Fragments(source)
	if err != nil {
		return "unknown"
	}
	for _, fragment := range fragments {
		if !inArchive[fragment] {
			return "stale"
		}
	}
	return "current"
}
