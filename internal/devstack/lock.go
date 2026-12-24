package devstack

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Holder names the caller on behalf of whom this process works (for example an edge session); it is shown to whoever finds the
// workspace busy. Empty means the command line of the process.
var Holder string

// ErrBusy is returned by the platform lock when another handle holds the workspace.
var ErrBusy = errors.New("workspace busy")

type holderInfo struct {
	Who   string    `json:"who"`
	Since time.Time `json:"since"`
}

// lock serializes operations on a workspace: one at a time per project. The holder is written beside the lock because the lock
// file itself cannot be read while it is held (Windows opens it without sharing).
func lock(work string) (func(), error) {
	release, err := lockOS(work)
	if errors.Is(err, ErrBusy) {
		return nil, busyError(work)
	}
	if err != nil {
		return nil, err
	}
	who := Holder
	if who == "" {
		who = strings.Join(os.Args, " ")
	}
	path := filepath.Join(work, ".lock.holder")
	if data, err := json.Marshal(holderInfo{Who: who, Since: time.Now()}); err == nil {
		_ = os.WriteFile(path, data, 0o600) // best effort: it only improves the message
	}
	return func() { _ = os.Remove(path); release() }, nil
}

func busyError(work string) error {
	project := filepath.Base(work)
	if project == "selection" { // the edge's lock is inside the project's folder
		project = filepath.Base(filepath.Dir(work))
	}
	msg := "another operation is deploying " + project
	var h holderInfo
	if data, err := os.ReadFile(filepath.Join(work, ".lock.holder")); err == nil && json.Unmarshal(data, &h) == nil && h.Who != "" {
		msg += fmt.Sprintf(" (%s, since %s)", clean(h.Who), h.Since.Format("15:04:05"))
	}
	return busy(msg + "; wait for it to finish and run the command again")
}

// busy says who holds the workspace, and is ErrBusy.
type busy string

func (b busy) Error() string { return string(b) }
func (busy) Unwrap() error   { return ErrBusy }

// clean drops control characters from text read from a file another process wrote.
func clean(s string) string {
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, s)
}
