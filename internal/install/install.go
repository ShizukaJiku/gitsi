// Package install publishes gitsi's own executable and computes file hashes. `update -publish` and `setup hub` share it (two
// modules that must not depend on each other).
package install

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/fsx"
)

// FileSHA256 computes a file's lowercase hexadecimal hash.
func FileSHA256(p string) (string, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// PublishSelf copies the executable src to dst (creating the folder; the copy is atomic: temporary file and rename) and returns
// the SHA256 of the result. When src and dst are the same file (even if the path is spelled differently) it copies nothing.
//
// On the hub, dst is the gitsi that serves the edges ('serve --stdio'): it may be running while publishing. Windows does not allow
// replacing an executable in use, but it does allow renaming it: it is moved aside to dst.old-<n> and the new one takes its place.
// Processes already running keep using the moved one; later publishes remove the moved copies nobody uses anymore.
func PublishSelf(src, dst string) (string, error) {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return "", err
	}
	cleanupAside(dst)
	if !sameFile(src, dst) {
		if err := copyFile(src, dst); err != nil {
			return "", err
		}
	}
	return FileSHA256(dst)
}

// sameFile compares by file identity, not by text: on Windows C:\x and c:/X are the same.
func sameFile(a, b string) bool {
	if filepath.Clean(a) == filepath.Clean(b) {
		return true
	}
	sa, err1 := os.Stat(a)
	sb, err2 := os.Stat(b)
	return err1 == nil && err2 == nil && os.SameFile(sa, sb)
}

// cleanupAside removes the dst.old* left by earlier replacements; those still in use fail silently and are retried later.
func cleanupAside(dst string) {
	old, _ := filepath.Glob(dst + ".old*")
	for _, o := range old {
		_ = os.Remove(o)
	}
}

// rename is fsx.RenameRetry; a variable so tests can make a step fail.
var rename = fsx.RenameRetry

// Replace puts newFile in place of dst, which may be an executable in use: Windows does not allow overwriting it, but it does
// allow renaming it, so dst is first moved aside to dst.old-<n> (its own name: an earlier copy may still be running). If the new
// one cannot be put in place, the previous one goes back; if that fails too, the error says where the previous one is, because
// dst no longer exists. The same holds if the process dies between the two renames: the previous one stays at dst.old-<n>.
func Replace(dst, newFile string) error {
	cleanupAside(dst)
	aside := fmt.Sprintf("%s.old-%d", dst, time.Now().UnixNano())
	if err := rename(dst, aside); err != nil {
		return fmt.Errorf("could not move the current executable aside: %w", err)
	}
	if err := rename(newFile, dst); err != nil {
		if rerr := rename(aside, dst); rerr != nil {
			return fmt.Errorf("could not put the new executable in place (%w) nor bring the previous one back (%v): the previous one is now %s; rename it to %s to use it again", err, rerr, aside, dst)
		}
		return fmt.Errorf("could not put the new executable in place (the previous one was restored): %w", err)
	}
	_ = os.Remove(aside) // still in use: removed by a later replacement
	return nil
}

func copyFile(src, dst string) (err error) {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.CreateTemp(filepath.Dir(dst), ".gitsi-publish-*")
	if err != nil {
		return err
	}
	tmp := out.Name()
	defer func() {
		if err != nil {
			os.Remove(tmp)
		}
	}()
	if _, err = io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	if runtime.GOOS != "windows" {
		if err = out.Chmod(0700); err != nil {
			out.Close()
			return err
		}
	}
	if err = out.Sync(); err != nil { // on disk before renaming: a power loss never leaves a half-written executable
		out.Close()
		return err
	}
	if err = out.Close(); err != nil {
		return err
	}
	if err = os.Rename(tmp, dst); err == nil {
		return nil
	}
	return Replace(dst, tmp) // dst in use
}
