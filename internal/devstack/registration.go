package devstack

import (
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
}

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

func archiveDigest(f *os.File) (string, error) {
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return "", err
	}
	sum := sha256.New()
	n, err := io.Copy(sum, io.LimitReader(f, mailbox.DefaultMaxSize+1))
	if err != nil {
		return "", err
	}
	if n > mailbox.DefaultMaxSize {
		return "", fmt.Errorf("registered project archive exceeds the limit of %d bytes", mailbox.DefaultMaxSize)
	}
	return hex.EncodeToString(sum.Sum(nil)), nil
}
