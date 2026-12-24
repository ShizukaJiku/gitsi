package machines

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/fsx"
)

// CopyEvery is how often the hub brings the copy of each reserve up to date.
const CopyEvery = 15 * time.Minute

// LockCopies is held by whoever copies to a reserve: the periodic copy, or a move, never both.
func LockCopies(wait time.Duration) (release func(), err error) {
	path, err := config.Path()
	if err != nil {
		return nil, err
	}
	return fsx.Lock(filepath.Join(filepath.Dir(path), "reserve-copy.lock"), wait)
}

// Copy is how the copy of what the hub holds goes on one reserve. The hub keeps one per reserve, and each reserve its own.
type Copy struct {
	At    time.Time `json:"at,omitzero"`    // the last complete one
	Tried time.Time `json:"tried,omitzero"` // the last time it was started
	Error string    `json:"error,omitempty"`
	From  Machine   `json:"from,omitzero"`  // on a reserve: the hub that made it
	Term  int       `json:"term,omitempty"` // on a reserve: the term of the latest hub that copied here (Mandate.Term)
	Kept  []string  `json:"kept,omitempty"` // on a machine that was replaced as the hub: folders with what the new one lacks
}

// Due reports whether it is time to make it again. A date in the future is a clock that was set back.
func (c Copy) Due(now time.Time) bool {
	since := now.Sub(c.Tried)
	return since < 0 || since >= CopyEvery
}

// Copies are the copies this machine knows about, by the identity of the reserve.
func (r Register) Copies() (map[string]Copy, error) {
	file, all := filepath.Join(r.Dir, "copies.json"), map[string]Copy{}
	b, err := fsx.ReadFileRetry(file)
	if errors.Is(err, fs.ErrNotExist) {
		return all, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, &all); err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	return all, nil
}

// KeepCopy changes what is known of the copy of the machine with that identity.
func (r Register) KeepCopy(id string, change func(*Copy)) error {
	release, err := fsx.Lock(filepath.Join(r.Dir, "machines.lock"), 5*time.Second)
	if err != nil {
		return fmt.Errorf("the register of machines: %w", err)
	}
	defer release()
	all, err := r.Copies()
	var unread *fs.PathError
	if errors.As(err, &unread) {
		return err // Kept would be lost, and what it names would expire
	}
	if err != nil {
		if all, err = r.startOver(); err != nil {
			return err
		}
	}
	c := all[id]
	change(&c)
	all[id] = c
	b, err := json.MarshalIndent(all, "", "  ")
	if err != nil {
		return err
	}
	return fsx.WriteFileAtomic(filepath.Join(r.Dir, "copies.json"), b, 0o600)
}

// startOver replaces a file that is not valid any more. The dates cost one more copy. Which folders were in Kept cannot be told, so
// everything set aside in the hub's home is.
func (r Register) startOver() (map[string]Copy, error) {
	self, err := LocalID()
	if err != nil {
		return nil, err
	}
	home := filepath.Dir(r.Dir)
	entries, err := os.ReadDir(home)
	if err != nil {
		return nil, err
	}
	var kept []string
	for _, e := range entries {
		if e.IsDir() && strings.Contains(e.Name(), ".before-") {
			kept = append(kept, filepath.Join(home, e.Name()))
		}
	}
	return map[string]Copy{self: {Kept: kept}}, nil
}

// CopiesDue are the reserves whose copy is to be brought up to date now.
func (r Register) CopiesDue(now time.Time) ([]Machine, error) {
	list, err := r.Reserves("")
	if err != nil || len(list) == 0 {
		return nil, err
	}
	all, _ := r.Copies() // one that cannot be read is written again
	var due []Machine
	for _, m := range list {
		if all[m.ID].Due(now) {
			due = append(due, m)
		}
	}
	return due, nil
}
