// Package update updates gitsi: the hub from the latest GitHub release (release.go), the edge from the hub over SSH (no internet
// needed).
//
// Flow: on the hub `gitsi update` (or `gitsi update -publish`, for the binary it already has) leaves a copy at <hub home>/gitsi.exe; on the edge `gitsi update` asks for the SHA256
// over SSH, downloads with scp, verifies and replaces the executable.
package update

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/dockercli"
	"github.com/ShizukaJiku/gitsi/internal/fsx"
	"github.com/ShizukaJiku/gitsi/internal/install"
	"github.com/ShizukaJiku/gitsi/internal/layout"
	"github.com/ShizukaJiku/gitsi/internal/module"
	"github.com/ShizukaJiku/gitsi/internal/progress"
	"github.com/ShizukaJiku/gitsi/internal/safe"
	"github.com/ShizukaJiku/gitsi/internal/transport"
	"github.com/ShizukaJiku/gitsi/internal/version"
)

type mod struct{}

// New returns the module.
func New() module.Module { return mod{} }

func (mod) Name() string { return "update" }

func (mod) Commands() []module.Command {
	return []module.Command{{
		Name:     "update",
		JSON:     true,
		Summary:  "Update gitsi: the hub from the latest release, an edge from the hub",
		Roles:    module.Both,
		NeedsHub: true, // does not apply on the hub: the dispatcher only requires it on the edge
		Run:      run,
		Flags:    []string{"-check", "-publish"},
	}}
}

func run(ctx context.Context, env *module.Env, args []string) error {
	fs := module.NewFlagSet("update", env.Stderr)
	publish := fs.Bool("publish", false, "(hub) publish this binary, and the other systems' gitsi given as files, for the edges")
	check := fs.Bool("check", false, "only check whether a different version exists")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if env.JSON && !*check {
		return errors.New("only -check has a JSON form")
	}
	self, err := os.Executable()
	if err != nil {
		return err
	}
	if env.Config.Role == config.RoleHub {
		if *publish {
			return publishSelf(ctx, env, self, fs.Args())
		}
		if fs.NArg() > 0 {
			return errors.New("usage: gitsi update [-check | -publish [file...]]")
		}
		return updateHub(ctx, env, self, *check)
	}
	if *publish {
		return errors.New("-publish only applies on the hub")
	}
	if fs.NArg() > 0 {
		return errors.New("usage: gitsi update [-check]")
	}
	f, ok := env.Transport.(transport.Fetcher)
	if !ok {
		return errors.New("the transport cannot download files")
	}
	return apply(ctx, env, f, self, *check)
}

func publishSelf(ctx context.Context, env *module.Env, self string, extra []string) error {
	lay, err := env.HubLayout(ctx) // on the hub it is computed from its own configuration
	if err != nil {
		return err
	}
	// 2.0 edges ask for their system's copy (update.binary); these go first, because watch announces the change of lay.Binary
	lines, err := publishPlatforms(lay.Home, self, extra)
	for _, l := range lines {
		fmt.Fprintln(env.Stdout, l)
	}
	if err != nil {
		return err
	}
	return publishHome(env, lay, self)
}

// publishHome publishes self where 1.x edges look (frozen) and the hub's sessions run from, and the docker client.
func publishHome(env *module.Env, lay layout.Layout, self string) error {
	dst := filepath.FromSlash(lay.Binary)
	sum, err := install.PublishSelf(self, dst)
	if err != nil {
		return err
	}
	fmt.Fprintln(env.Stdout, "Published: "+dst)
	fmt.Fprintln(env.Stdout, "SHA256:    "+sum)
	// the official docker client, when this hub has it, for 'gitsi docker' on the edges
	_, err = dockercli.Publish(lay.Home, env.Stdout)
	return err
}

func apply(ctx context.Context, env *module.Env, f transport.Fetcher, self string, checkOnly bool) error {
	// With -v each step goes to stderr with its relative time and the file's state: if something removes or locks the executable
	// (an antivirus), it shows at WHICH step it happens.
	t0 := time.Now()
	trace := func(format string, a ...any) {
		env.Debugf("update +%dms: "+format, append([]any{time.Since(t0).Milliseconds()}, a...)...)
	}
	// the hub says where its gitsi for this system is, and its hash
	endAsk := env.Progress().Phase("Asking the hub")
	var bin binaryResult
	err := env.CallHub(ctx, binaryOp, binaryArgs{OS: runtime.GOOS, Arch: runtime.GOARCH}, &bin, nil)
	endAsk()
	if err != nil {
		return err
	}
	remote, want, size := bin.Path, validSum(bin.SHA256), bin.Size
	if err := safe.Path("binary path", remote); err != nil {
		return err
	}
	if want == "" || size <= 0 {
		return fmt.Errorf("the hub announced an invalid hash or size for %s; nothing was replaced", remote)
	}
	trace("the hub publishes %s: sha256 %s, %d bytes", remote, progress.ShortDigest(want), size)
	cur, err := install.FileSHA256(self)
	if err != nil {
		return err
	}
	trace("current executable %s: sha256 %s; %s", self, progress.ShortDigest(cur), describeFile(self))
	if checkOnly {
		env.Debugf("sha256: this machine %s, the hub %s", cur, want)
		_, hub, err := env.RefreshHubLayout(ctx)
		if err != nil {
			env.Debugf("the hub's version: %v", err)
		}
		hub, _, _ = strings.Cut(hub, " ")
		if env.JSON {
			return env.PrintJSON(struct {
				Current  string `json:"current"`
				Hub      string `json:"hub,omitempty"`
				UpToDate bool   `json:"up_to_date"`
			}{version.Version, hub, cur == want})
		}
		if cur != want {
			switch hub {
			case "":
				hub = "another gitsi"
			case version.Version:
				hub = "another build of gitsi " + hub
			default:
				hub = "gitsi " + hub
			}
			fmt.Fprintf(env.Stdout, "The hub publishes %s; this machine has %s. Run 'gitsi update'.\n", hub, version.Version)
			return nil
		}
	}
	if cur == want {
		fmt.Fprintln(env.Stdout, "gitsi is up to date.")
		if checkOnly {
			return nil
		}
		return publishReserve(env, self)
	}
	// one update at a time: two would cross their renames (one moving the executable aside while the other has just done so)
	release, err := lockUpdate()
	if err != nil {
		return err
	}
	defer release()
	removeStaleDownloads(self)
	// a name of its own: another update running at the same time must not delete or overwrite this download
	tf, err := os.CreateTemp(filepath.Dir(self), filepath.Base(self)+".new-*")
	if err != nil {
		return fmt.Errorf("could not create the download file next to %s: %w", self, err)
	}
	tmp := tf.Name()
	tf.Close()
	trace("downloading with scp to %s", tmp)
	cb := env.Progress().Transfer("Downloading gitsi", size, "verifying")
	var endDownload func()
	if cb == nil {
		endDownload = env.Progress().Phase("Downloading gitsi") // with -q or a small file there is no percentage: it only says so if slow
	} else {
		endDownload = install.WatchSize(tmp, size, cb)
	}
	ferr := f.Fetch(ctx, remote, tmp)
	endDownload()
	trace("scp ended (error: %v); downloaded file: %s", ferr, describeFile(tmp))
	if ferr != nil {
		_ = os.Remove(tmp)
		return ferr
	}
	if cb != nil {
		cb(size, size) // closes the progress line (watching only sees partial sizes)
	}
	if st, serr := os.Stat(tmp); size > 0 && serr == nil && st.Size() != size {
		_ = os.Remove(tmp)
		return fmt.Errorf("the download is incomplete: %d of %d bytes; nothing was replaced", st.Size(), size)
	}
	got, herr := install.FileSHA256(tmp)
	if herr != nil {
		// The file was just downloaded fine (scp ended): being unable to read it now means something removed or locked it.
		_ = os.Remove(tmp)
		return fmt.Errorf("could not read the download (%s): %w; the file disappeared or was locked right after downloading it (an antivirus?); nothing was replaced", tmp, herr)
	}
	trace("downloaded sha256 %s (expected %s)", progress.ShortDigest(got), progress.ShortDigest(want))
	if got != want {
		_ = os.Remove(tmp)
		return fmt.Errorf("the downloaded hash does not match (expected %s, got %s); nothing was replaced", want, got)
	}
	if err := checkBinary(tmp); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("the hub publishes a gitsi this machine cannot run (%w); nothing was replaced", err)
	}
	if runtime.GOOS != "windows" {
		if err := os.Chmod(tmp, 0700); err != nil {
			_ = os.Remove(tmp)
			return err
		}
	}
	trace("hash correct: moving the current executable aside and putting the new one in place")
	if err := install.Replace(self, tmp); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	trace("replacement done; %s", describeFile(self))
	if err := verifyInstalled(self, want); err != nil {
		return err
	}
	if env.Verbose && postCheckDelay > 0 { // a delayed detection would remove it a moment after it is put in place
		trace("waiting %v to check the installed executable again", postCheckDelay)
		time.Sleep(postCheckDelay)
		trace("late check: %s", describeFile(self))
		if err := verifyInstalled(self, want); err != nil {
			return err
		}
	}
	fmt.Fprintf(env.Stdout, "Updated. SHA256 %s\n", progress.ShortDigest(want))
	return publishReserve(env, self)
}

// publishReserve leaves self, on a machine that may become the hub, where the hub runs it to copy there.
func publishReserve(env *module.Env, self string) error {
	if env.Config.Reserve.Host == "" {
		return nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	dst := filepath.FromSlash(layout.ForHub(env.Config, home).Binary)
	if _, err := install.PublishSelf(self, dst); err != nil {
		return fmt.Errorf("the hub copies to this machine with %s, which could not be updated (run gitsi update again): %w", dst, err)
	}
	return nil
}

// lockUpdate takes the lock that lets only one update run for this user. It waits only briefly (a program that opened the
// file without sharing): another update can take minutes.
func lockUpdate() (func(), error) {
	p, err := config.Path()
	if err != nil {
		return nil, err
	}
	release, err := fsx.Lock(filepath.Join(filepath.Dir(p), "update.lock"), 2*time.Second)
	if errors.Is(err, fsx.ErrLocked) {
		return nil, errors.New("another gitsi update is running: wait for it to end")
	}
	return release, err
}

// removeStaleDownloads removes the downloads an interrupted update left next to the executable. A recent one may belong to an
// update running right now, so only those older than an hour go.
func removeStaleDownloads(self string) {
	left, _ := filepath.Glob(self + ".new*")
	for _, p := range left {
		if st, err := os.Stat(p); err == nil && time.Since(st.ModTime()) > time.Hour {
			_ = os.Remove(p)
		}
	}
}

// postCheckDelay is the wait, only with -v, before the second check of the installed executable. A variable: tests do not wait.
var postCheckDelay = 2 * time.Second

// describeFile summarizes a file's state for diagnostics: it exists (size and time) or the reason it cannot be seen.
func describeFile(path string) string {
	st, err := os.Stat(path)
	if err != nil {
		return "does NOT exist or is not accessible (" + err.Error() + ")"
	}
	return fmt.Sprintf("exists, %d bytes, modified %s", st.Size(), st.ModTime().Format("15:04:05"))
}

// verifyInstalled checks that the installed executable exists and is the published one: if something changed or removed it
// right after it was put in place, it is reported now and not when the next command runs.
func verifyInstalled(self, want string) error {
	got, err := install.FileSHA256(self)
	if err != nil {
		return fmt.Errorf("after replacing, the installed executable %s cannot be read: %w (something may have removed or locked it, e.g. an antivirus)", self, err)
	}
	if got != want {
		return fmt.Errorf("after replacing, the installed executable does not match the published one (expected %s, found %s)", progress.ShortDigest(want), progress.ShortDigest(got))
	}
	return nil
}
