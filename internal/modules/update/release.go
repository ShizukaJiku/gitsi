package update

// The hub updates itself from the project's latest GitHub release and publishes it; the edges keep getting theirs from the hub.

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	goversion "go/version"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/install"
	"github.com/ShizukaJiku/gitsi/internal/module"
	"github.com/ShizukaJiku/gitsi/internal/version"
)

// releases is where the releases are published, as in scripts/install.ps1; a variable so tests serve their own.
var releases = "https://github.com/ShizukaJiku/gitsi/releases"

const (
	maxSums    = 64 << 10
	maxArchive = 200 << 20 // the archives and what they hold: about 10 and 25 MiB
	// releaseTimeout bounds the whole update, so that a stalled download ends.
	releaseTimeout = 15 * time.Minute
)

// sumsLine is an archive in SHA256SUMS.txt, as scripts/build.ps1 names them.
var sumsLine = regexp.MustCompile(`(?m)^([0-9a-f]{64})  (gitsi-([0-9]+\.[0-9]+\.[0-9]+)-((windows|linux|darwin)-(?:amd64|arm64))\.(?:zip|tar\.gz))\r?$`)

// asset is one platform's archive of a release.
type asset struct{ name, sha256, goos string }

// updateHub brings the latest release to the hub and publishes it for the edges, with the gitsi of every other system the hub
// already publishes. A local build, newer than the release or of its same version, stays as it is.
func updateHub(ctx context.Context, env *module.Env, self string, checkOnly bool) error {
	ctx, cancel := context.WithTimeout(ctx, releaseTimeout)
	defer cancel()
	latest, assets, err := latestRelease(ctx, env)
	if err != nil {
		return err
	}
	order := compareVersion(version.Version, latest)
	if checkOnly {
		if env.JSON {
			return env.PrintJSON(struct {
				Current  string `json:"current"`
				Release  string `json:"release"`
				UpToDate bool   `json:"up_to_date"`
			}{version.Version, latest, order >= 0})
		}
		if order < 0 {
			fmt.Fprintf(env.Stdout, "The latest release is gitsi %s; this machine has %s. Run 'gitsi update'.\n", latest, version.Version)
			return nil
		}
	}
	if order > 0 {
		fmt.Fprintf(env.Stdout, "This gitsi (%s) is newer than the latest release (%s).\n", version.Version, latest)
		return nil
	}
	if checkOnly {
		fmt.Fprintln(env.Stdout, "gitsi is up to date.")
		return nil
	}

	lay, err := env.HubLayout(ctx)
	if err != nil {
		return err
	}
	release, err := lockUpdate()
	if err != nil {
		return err
	}
	defer release()
	removeStaleDownloads(self)

	// everything is downloaded before anything is replaced: a failure half-way leaves the hub and its edges as they were
	own := runtime.GOOS + "-" + runtime.GOARCH
	a, ok := assets[own]
	if !ok {
		return fmt.Errorf("the release %s has no gitsi for %s", latest, own)
	}
	tf, err := os.CreateTemp(filepath.Dir(self), filepath.Base(self)+".new-*") // in its folder: it is put in place with a rename
	if err != nil {
		return fmt.Errorf("could not create the download file next to %s: %w", self, err)
	}
	tmp := tf.Name()
	tf.Close()
	defer os.Remove(tmp) // already moved when it took the place of the current one
	if err := fetchAsset(ctx, env, latest, a, tmp); err != nil {
		return err
	}
	if err := checkBinary(tmp); err != nil {
		return fmt.Errorf("the release has a gitsi this machine cannot run (%w); nothing was replaced", err)
	}
	want, err := install.FileSHA256(tmp)
	if err != nil {
		return fmt.Errorf("could not read the download (%s): %w; nothing was replaced", tmp, err)
	}
	if order == 0 {
		cur, err := install.FileSHA256(self)
		if err != nil {
			return err
		}
		if cur != want {
			fmt.Fprintf(env.Stdout, "This gitsi is another build of %s, the latest release: it stays as it is. 'gitsi update -publish' publishes it.\n", latest)
			return nil
		}
	}
	dir, err := os.MkdirTemp("", "gitsi-update-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	others, err := fetchOthers(ctx, env, lay.Home, latest, assets, dir)
	if err != nil {
		return err
	}

	// The edges' copies go first: watch announces the update when <home>/gitsi.exe changes, which may be this very executable, and
	// an edge asks for its copy at once. Also when it was up to date: an earlier update may have been cut before publishing.
	lines, err := publishPlatforms(lay.Home, tmp, others)
	for _, l := range lines {
		fmt.Fprintln(env.Stdout, l)
	}
	if err != nil {
		return err
	}
	if order == 0 {
		fmt.Fprintln(env.Stdout, "gitsi is up to date.")
		return publishHome(env, lay, self)
	}
	if runtime.GOOS != "windows" {
		if err := os.Chmod(tmp, 0o700); err != nil {
			return err
		}
	}
	if err := install.Replace(self, tmp); err != nil {
		return fmt.Errorf("the edges already get gitsi %s, but this machine keeps %s; run 'gitsi update' again: %w", latest, version.Version, err)
	}
	if err := verifyInstalled(self, want); err != nil {
		return err
	}
	fmt.Fprintf(env.Stdout, "Updated: gitsi %s -> %s\n", version.Version, latest)
	return publishHome(env, lay, self)
}

// fetchOthers downloads to dir the release's gitsi for each other system the hub publishes in <home>/bin.
func fetchOthers(ctx context.Context, env *module.Env, home, latest string, assets map[string]asset, dir string) ([]string, error) {
	entries, err := os.ReadDir(filepath.Join(filepath.FromSlash(home), "bin"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	var files []string
	for _, e := range entries {
		goos, goarch, _ := strings.Cut(e.Name(), "-")
		if goos == runtime.GOOS && goarch == runtime.GOARCH {
			continue
		}
		if _, err := os.Stat(filepath.FromSlash(platformPath(home, goos, goarch))); err != nil {
			continue // a folder that is not gitsi's
		}
		a, ok := assets[e.Name()]
		if !ok {
			fmt.Fprintf(env.Stderr, "Warning: the release %s has no gitsi for %s: its edges keep the one already published\n", latest, e.Name())
			continue
		}
		file := filepath.Join(dir, e.Name())
		if err := fetchAsset(ctx, env, latest, a, file); err != nil {
			return nil, err
		}
		files = append(files, file)
	}
	return files, nil
}

// compareVersion orders two versions: -1 when a is older than b. What follows a "+" does not count, and a "-rc1" goes before its
// release. shortcut: two pre-releases of the same version count as equal, enough while releases (b) are always X.Y.Z.
func compareVersion(a, b string) int {
	a, _, _ = strings.Cut(a, "+")
	number, pre, _ := strings.Cut(a, "-")
	if c := goversion.Compare("go"+number, "go"+b); c != 0 || pre == "" {
		return c
	}
	return -1
}

// latestRelease reads the latest release's version and its archives by platform ("windows-amd64").
func latestRelease(ctx context.Context, env *module.Env) (string, map[string]asset, error) {
	defer env.Progress().Phase("Asking for the latest release")()
	body, err := download(ctx, releases+"/latest/download/SHA256SUMS.txt", maxSums, nil)
	if err != nil {
		return "", nil, err
	}
	latest, assets := "", map[string]asset{}
	for _, m := range sumsLine.FindAllStringSubmatch(string(body), -1) {
		latest = m[3]
		assets[m[4]] = asset{name: m[2], sha256: m[1], goos: m[5]}
	}
	if latest == "" {
		return "", nil, errors.New("the latest release lists no gitsi in its SHA256SUMS.txt")
	}
	return latest, assets, nil
}

// fetchAsset downloads an archive, checks its SHA256 and writes the gitsi it holds to dst.
func fetchAsset(ctx context.Context, env *module.Env, latest string, a asset, dst string) error {
	// by its version, not 'latest': a release published right now would not match the sums already read
	body, err := download(ctx, releases+"/download/v"+latest+"/"+a.name, maxArchive, func(total int64) func(done, total int64) {
		return env.Progress().Transfer("Downloading "+a.name, total, "verifying")
	})
	if err != nil {
		return err
	}
	if sum := sha256.Sum256(body); hex.EncodeToString(sum[:]) != a.sha256 {
		return fmt.Errorf("the SHA256 of %s does not match (expected %s, got %x); nothing was replaced", a.name, a.sha256, sum)
	}
	if err := extract(body, a.goos, dst); err != nil {
		return fmt.Errorf("%s: %w; nothing was replaced", a.name, err)
	}
	return nil
}

// extract writes the gitsi inside a release archive (.zip for Windows, .tar.gz for the rest) to dst.
func extract(body []byte, goos, dst string) error {
	if goos == "windows" {
		z, err := zip.NewReader(bytes.NewReader(body), int64(len(body)))
		if err != nil {
			return err
		}
		f, err := z.Open(exeName(goos))
		if err != nil {
			return err
		}
		defer f.Close()
		return writeProgram(f, dst)
	}
	gz, err := gzip.NewReader(bytes.NewReader(body))
	if err != nil {
		return err
	}
	for tr := tar.NewReader(gz); ; {
		h, err := tr.Next()
		if err == io.EOF {
			return errors.New("it holds no gitsi")
		}
		if err != nil {
			return err
		}
		if h.Name == exeName(goos) && h.Typeflag == tar.TypeReg {
			return writeProgram(tr, dst)
		}
	}
}

func writeProgram(r io.Reader, dst string) error {
	f, err := os.Create(dst)
	if err != nil {
		return err
	}
	n, err := io.Copy(f, io.LimitReader(r, maxArchive+1))
	if err == nil && n > maxArchive {
		err = errors.New("the gitsi it holds is too large")
	}
	if err == nil {
		err = f.Sync() // on disk before it takes the place of the current one
	}
	return errors.Join(err, f.Close())
}

// download returns what url answers, up to limit bytes. progress, when given, makes the callback for a body of that size.
func download(ctx context.Context, url string, limit int64, progress func(total int64) func(done, total int64)) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("could not download the release: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("could not download %s: the server answered %s", url, resp.Status)
	}
	body := io.LimitReader(resp.Body, limit+1)
	if progress != nil && resp.ContentLength > 0 {
		if cb := progress(resp.ContentLength); cb != nil {
			body = io.TeeReader(body, &counter{total: resp.ContentLength, report: cb})
		}
	}
	b, err := io.ReadAll(body)
	if err != nil {
		return nil, fmt.Errorf("the download of %s was cut: %w", url, err)
	}
	if int64(len(b)) > limit {
		return nil, fmt.Errorf("%s is larger than expected (over %d bytes)", url, limit)
	}
	return b, nil
}

// counter reports how many bytes went through it.
type counter struct {
	done, total int64
	report      func(done, total int64)
}

func (c *counter) Write(p []byte) (int, error) {
	c.done += int64(len(p))
	c.report(c.done, c.total)
	return len(p), nil
}
