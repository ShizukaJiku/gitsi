// Package cleanup gathers gitsi's retention rules: what is removed automatically, when and where. There are no background
// processes: cleanup is triggered by using gitsi (when a session opens on the hub, when the mailbox is used, when receiving), at
// most once per Interval, and `gitsi clean` runs it on demand (with -dry-run it only shows it).
package cleanup

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/fsx"
	"github.com/ShizukaJiku/gitsi/internal/layout"
	"github.com/ShizukaJiku/gitsi/internal/machines"
	"github.com/ShizukaJiku/gitsi/internal/mailbox"
	"github.com/ShizukaJiku/gitsi/internal/mirror"
	"github.com/ShizukaJiku/gitsi/internal/progress"
)

// Retention periods.
const (
	MailboxMaxAge = 14 * 24 * time.Hour // hub mailbox items (inbox and outbox)
	JobsMaxAge    = 14 * 24 * time.Hour // finished and lost jobs (running ones are never touched)
	WorkMaxAge    = 30 * 24 * time.Hour // a run -repo working clone nobody used
	PartMaxAge    = 7 * 24 * time.Hour  // abandoned partial downloads
	ClipMaxAge    = 7 * 24 * time.Hour  // copies left by 'take -clip'
	AsideMaxAge   = 7 * 24 * time.Hour  // the mailbox a change of hub set aside
	// MirrorReportMaxAge: an edge's mirror report on the hub that no cycle renewed (the edge stopped mirroring, or is gone).
	MirrorReportMaxAge = 14 * 24 * time.Hour
	// MirrorOrphanMinAge: a local mirror copy of a repo no longer followed is left alone this long (it may be a mirror add in
	// progress, whose configuration is saved at the end).
	MirrorOrphanMinAge = 24 * time.Hour
	Interval           = time.Hour // automatic cleanup never runs more often than this
)

// Removed is something that was removed (or would be, with dry-run).
type Removed struct {
	What string        `json:"what"` // "inbox", "outbox", "job", "work clone", "partial", "clipboard", "old mailbox", "mirror report", "mirror copy"
	Name string        `json:"name"`
	Size int64         `json:"size"`
	Age  time.Duration `json:"age_ns"`
}

// Due reports whether cleanup is due (the marker is older than Interval) and, if so, renews it. That way several sessions in a row
// do not walk the folders every time.
func Due(marker string, now time.Time) bool {
	if st, err := os.Stat(marker); err == nil && now.Sub(st.ModTime()) < Interval {
		return false
	}
	_ = os.MkdirAll(filepath.Dir(marker), 0o700)
	if f, err := os.Create(marker); err == nil {
		f.Close()
		_ = os.Chtimes(marker, now, now)
	}
	return true
}

// Mailbox removes the mailbox items created before now-MailboxMaxAge.
func Mailbox(st *mailbox.Store, now time.Time, dry bool) []Removed {
	var out []Removed
	for _, b := range []mailbox.Box{mailbox.Inbox, mailbox.Outbox} {
		out = append(out, orphans(filepath.Join(st.Root, string(b)), now, dry)...)
		items, err := st.List(b)
		if err != nil {
			continue
		}
		for _, it := range items {
			if age := now.Sub(it.Created); age > MailboxMaxAge {
				if dry || st.Remove(b, it.ID) == nil {
					out = append(out, Removed{What: string(b), Name: it.Name + " (" + progress.ShortID(it.ID) + ")", Size: it.Size, Age: age})
				}
			}
		}
	}
	return out
}

// orphans removes what a cut off send left in a box, older than PartMaxAge: its content (.add-*) or an item folder without
// meta.json. No list shows them. (Uploads in pieces, .part-*, are pruned by the mailbox itself.)
func orphans(box string, now time.Time, dry bool) []Removed {
	entries, err := os.ReadDir(box)
	if err != nil {
		return nil
	}
	var out []Removed
	for _, e := range entries {
		p := filepath.Join(box, e.Name())
		if e.IsDir() {
			if strings.HasPrefix(e.Name(), ".") {
				continue
			}
			if _, err := os.Stat(filepath.Join(p, "meta.json")); !errors.Is(err, os.ErrNotExist) {
				continue
			}
		} else if !strings.HasPrefix(e.Name(), ".add-") {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		if age := now.Sub(info.ModTime()); age > PartMaxAge {
			size := dirSize(p)
			if dry || os.RemoveAll(p) == nil {
				out = append(out, Removed{What: "partial", Name: e.Name(), Size: size, Age: age})
			}
		}
	}
	return out
}

// Jobs removes the folders of jobs that finished (they have an 'exit' file) more than JobsMaxAge ago, and of lost ones (a
// reboot cut them off: no 'exit' and no worker) whose log is that old. A running job is never touched.
func Jobs(dir string, now time.Time, dry bool) []Removed {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []Removed
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		jd := filepath.Join(dir, e.Name())
		ended, ok := jobEnd(jd)
		if !ok {
			continue
		}
		if age := now.Sub(ended); age > JobsMaxAge {
			size := dirSize(jd)
			if dry || os.RemoveAll(jd) == nil {
				out = append(out, Removed{What: "job", Name: e.Name(), Size: size, Age: age})
			}
		}
	}
	return out
}

// jobEnd is when the job of folder jd ended; false while it runs, or when that cannot be told.
func jobEnd(jd string) (time.Time, bool) {
	if st, err := os.Stat(filepath.Join(jd, "exit")); err == nil {
		return st.ModTime(), true
	}
	if _, err := os.Stat(filepath.Join(jd, "meta.json")); err != nil {
		return time.Time{}, false // a job of an earlier version: it has no lock to ask
	}
	st, err := os.Stat(filepath.Join(jd, "out.log"))
	if err != nil || jobRunning(jd) {
		return time.Time{}, false
	}
	return st.ModTime(), true
}

// jobRunning reports whether the worker of the job still holds its lock (or whether it cannot be told).
func jobRunning(jd string) bool {
	release, err := fsx.Lock(filepath.Join(jd, "running"), 0)
	if err != nil {
		return true
	}
	release()
	return false
}

// Work removes the working clones of run -repo (<home>/work/<repo>) not used for WorkMaxAge: they keep build output and
// nothing else removes them. A clone a run holds, or with a job running in it, stays.
func Work(dir, jobsDir string, now time.Time, dry bool) []Removed {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []Removed
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		clone := filepath.Join(dir, e.Name())
		if strings.HasPrefix(e.Name(), goneClone) { // a file of it was in use
			if !dry {
				_ = os.RemoveAll(clone)
			}
			continue
		}
		lock := clone + ".run-lock"
		var used time.Time
		for _, p := range []string{lock, filepath.Join(clone, ".git", "index"), filepath.Join(clone, ".git", "HEAD"), filepath.Join(clone, ".git", "FETCH_HEAD")} {
			if st, err := os.Stat(p); err == nil && st.ModTime().After(used) {
				used = st.ModTime()
			}
		}
		age := now.Sub(used)
		if used.IsZero() || age <= WorkMaxAge { // zero: not a clone of gitsi's
			continue
		}
		release, err := fsx.Lock(lock, 0)
		if err != nil {
			continue
		}
		if !jobIn(jobsDir, clone) {
			// out of the way first: half a clone would make every later run fail. With a file in use it stays whole, or goes later
			gone := filepath.Join(dir, fmt.Sprintf("%s%d-%s", goneClone, now.UnixNano(), e.Name()))
			if size := dirSize(clone); dry || os.Rename(clone, gone) == nil {
				if !dry {
					_ = os.RemoveAll(gone)
				}
				out = append(out, Removed{What: "work clone", Name: e.Name(), Size: size, Age: age})
			}
		}
		release()
	}
	return out
}

// goneClone starts the name of a clone on its way out.
const goneClone = ".gone-"

// Inside reports whether a hub's folder is root or inside it.
func Inside(folder, root string) bool {
	norm := func(p string) string { return strings.ToLower(path.Clean(strings.ReplaceAll(p, "\\", "/"))) + "/" }
	return folder != "" && strings.HasPrefix(norm(folder), norm(root))
}

// jobIn reports whether a job is running in the folder or inside it.
func jobIn(jobsDir, folder string) bool {
	metas, _ := filepath.Glob(filepath.Join(jobsDir, "*", "meta.json"))
	for _, p := range metas {
		var meta struct {
			Cwd string `json:"cwd"`
		}
		data, err := os.ReadFile(p)
		if err != nil || json.Unmarshal(data, &meta) != nil || !Inside(meta.Cwd, folder) {
			continue
		}
		if jobRunning(filepath.Dir(p)) {
			return true
		}
	}
	return false
}

// Parts removes the partial downloads of 'take' (.gitsi-<id>.part) abandoned in dir more than PartMaxAge ago. Recent ones are
// kept: 'take' resumes from them.
func Parts(dir string, now time.Time, dry bool) []Removed {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []Removed
	for _, e := range entries {
		n := e.Name()
		if e.IsDir() || !strings.HasPrefix(n, ".gitsi-") || !strings.HasSuffix(n, ".part") {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		if age := now.Sub(info.ModTime()); age > PartMaxAge {
			if dry || os.Remove(filepath.Join(dir, n)) == nil {
				out = append(out, Removed{What: "partial", Name: n, Size: info.Size(), Age: age})
			}
		}
	}
	return out
}

// Clips removes the copies left by 'take -clip' (one folder per item under root) older than ClipMaxAge.
func Clips(root string, now time.Time, dry bool) []Removed {
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil
	}
	var out []Removed
	for _, e := range entries {
		info, err := e.Info()
		if err != nil || !e.IsDir() {
			continue
		}
		if age := now.Sub(info.ModTime()); age > ClipMaxAge {
			p := filepath.Join(root, e.Name())
			size := dirSize(p)
			if dry || os.RemoveAll(p) == nil {
				out = append(out, Removed{What: "clipboard", Name: e.Name(), Size: size, Age: age})
			}
		}
	}
	return out
}

func dirSize(p string) int64 {
	var n int64
	_ = filepath.WalkDir(p, func(_ string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			if info, err := d.Info(); err == nil {
				n += info.Size()
			}
		}
		return nil
	})
	return n
}

// Hub applies the hub's retention: mailbox and jobs, in the folders the hub itself decides.
func Hub(lay layout.Layout, now time.Time, dry bool) []Removed {
	st := &mailbox.Store{Root: filepath.FromSlash(lay.Mailbox)}
	out := append(Mailbox(st, now, dry), Jobs(filepath.FromSlash(lay.Jobs), now, dry)...)
	out = append(out, Work(filepath.Join(filepath.FromSlash(lay.Home), "work"), filepath.FromSlash(lay.Jobs), now, dry)...)
	out = append(out, Aside(lay, now, dry)...)
	return append(out, MirrorReports(mirror.Dir(lay.Home), now, dry)...)
}

// Aside removes the mailboxes that a change of hub set aside (<mailbox>.before-<date>) more than AsideMaxAge ago: the new hub got
// what they held. One that may hold what no other machine has is in Copy.Kept, and only the user deletes it.
func Aside(lay layout.Layout, now time.Time, dry bool) []Removed {
	all, err := machines.Register{Dir: filepath.Join(filepath.FromSlash(lay.Home), machines.Folder)}.Copies()
	if err != nil {
		return nil // which ones to keep cannot be told
	}
	box := filepath.FromSlash(lay.Mailbox)
	entries, err := os.ReadDir(filepath.Dir(box))
	if err != nil {
		return nil
	}
	var out []Removed
	for _, e := range entries {
		date, ok := strings.CutPrefix(e.Name(), filepath.Base(box)+".before-")
		since, err := time.ParseInLocation("20060102-150405.000", date, time.Local) // a rename does not change the folder's own date
		if !ok || err != nil || !e.IsDir() || now.Sub(since) <= AsideMaxAge {
			continue
		}
		p, kept := filepath.Join(filepath.Dir(box), e.Name()), false
		for _, c := range all {
			kept = kept || slices.ContainsFunc(c.Kept, func(k string) bool { return strings.EqualFold(filepath.Clean(k), p) })
		}
		if kept {
			continue
		}
		if size := dirSize(p); dry || os.RemoveAll(p) == nil {
			out = append(out, Removed{What: "old mailbox", Name: e.Name(), Size: size, Age: now.Sub(since)})
		}
	}
	return out
}

// MirrorReports removes the edges' mirror reports (internal/mirror) older than MirrorReportMaxAge: each cycle renews its edge's,
// so an old one belongs to an edge that no longer mirrors, and would otherwise show as stale for ever.
func MirrorReports(dir string, now time.Time, dry bool) []Removed {
	files, _ := filepath.Glob(filepath.Join(dir, "*.json"))
	var out []Removed
	for _, p := range files {
		info, err := os.Stat(p)
		if err != nil {
			continue
		}
		if age := now.Sub(info.ModTime()); age > MirrorReportMaxAge {
			if dry || os.Remove(p) == nil {
				out = append(out, Removed{What: "mirror report", Name: strings.TrimSuffix(filepath.Base(p), ".json"), Size: info.Size(), Age: age})
			}
		}
	}
	return out
}

// Mirrors removes the edge's local mirror copies (<dir>/<name>.git) of repos it no longer follows (keep: the followed names, without
// case, as config.Mirror compares them). They are left behind when a mirror is removed from config.json by hand, or when gitsi
// mirror rm could not finish.
func Mirrors(dir string, keep []string, now time.Time, dry bool) []Removed {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []Removed
	for _, e := range entries {
		name, ok := strings.CutSuffix(e.Name(), ".git")
		if !e.IsDir() || !ok || slices.ContainsFunc(keep, func(k string) bool { return strings.EqualFold(k, name) }) {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		if age := now.Sub(info.ModTime()); age > MirrorOrphanMinAge {
			p := filepath.Join(dir, e.Name())
			size := dirSize(p)
			if dry || os.RemoveAll(p) == nil {
				out = append(out, Removed{What: "mirror copy", Name: name, Size: size, Age: age})
			}
		}
	}
	return out
}

// HubAuto is the hub's automatic cleanup: at most once per Interval (marker in <home>/.cleanup).
func HubAuto(lay layout.Layout, now time.Time) []Removed {
	if !Due(filepath.Join(filepath.FromSlash(lay.Home), ".cleanup"), now) {
		return nil
	}
	return Hub(lay, now, false)
}

// ClipRoot is where 'take -clip' leaves files and folders to paste: %LOCALAPPDATA%\gitsi\clipboard.
func ClipRoot() (string, error) {
	d, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(d, "gitsi", "clipboard"), nil
}

// ReceiveDir is where 'take' leaves what it receives when -dir is not given: %USERPROFILE%\Downloads\gitsi.
func ReceiveDir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return "."
	}
	return filepath.Join(home, "Downloads", "gitsi")
}
