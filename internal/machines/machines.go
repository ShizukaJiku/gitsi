// Package machines is the hub's register of the machines that use it. Each one has an identity that does not change with its
// address, its Windows name, its user or its key, and an alias the user chooses, so that a command can say "laptop" where it would
// say user@machine (docs/DECISIONS.md, D50).
package machines

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/fsx"
	"github.com/ShizukaJiku/gitsi/internal/ident"
	"github.com/ShizukaJiku/gitsi/internal/layout"
)

// Folder is the register's folder inside the hub's home: it is part of the hub's state.
const Folder = "machines"

// maxFormer is how many earlier names of a machine are remembered.
const maxFormer = 5

var (
	idRe    = regexp.MustCompile(`^[0-9a-f]{32}$`)
	aliasRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,31}$`)
)

// Machine is one registered machine.
type Machine struct {
	ID      string   `json:"id"`
	Alias   string   `json:"alias,omitempty"`
	Name    string   `json:"name"`             // user@machine, as it declares itself now
	Former  []string `json:"former,omitempty"` // the names it had before, the latest first
	Version string   `json:"version,omitempty"`
	Reserve Reserve  `json:"reserve,omitzero"` // set when it may become the hub
}

// Valid refuses what a machine must not declare about itself: it is kept on the hub and shown to the others.
func (m Machine) Valid() error {
	if !idRe.MatchString(m.ID) || !ident.Valid(m.Name) || len(m.Version) > 80 {
		return errors.New("invalid machine identity")
	}
	return nil
}

// Label is how a message names the machine: its alias, or its name when it has none.
func (m Machine) Label() string {
	if m.Alias != "" {
		return m.Alias
	}
	return m.Name
}

// Register is the hub's file of machines.
type Register struct{ Dir string }

// Of is the register of the hub with this configuration.
func Of(cfg *config.Config) Register {
	home, _ := os.UserHomeDir()
	return Register{Dir: filepath.FromSlash(path.Join(layout.ForHub(cfg, home).Home, Folder))}
}

func (r Register) file() string { return filepath.Join(r.Dir, "machines.json") }

// List returns the registered machines, by name; none when nobody registered yet.
func (r Register) List() ([]Machine, error) {
	b, err := fsx.ReadFileRetry(r.file())
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var list []Machine
	if err := json.Unmarshal(b, &list); err != nil {
		return nil, fmt.Errorf("%s: %w", r.file(), err)
	}
	return list, nil
}

// update changes the register under a lock between processes; change returns false when there is nothing to save.
func (r Register) update(change func(*[]Machine) (bool, error)) error {
	release, err := fsx.Lock(filepath.Join(r.Dir, "machines.lock"), 5*time.Second)
	if err != nil {
		return fmt.Errorf("the register of machines: %w", err)
	}
	defer release()
	list, err := r.List()
	if err != nil {
		return err
	}
	if save, err := change(&list); err != nil || !save {
		return err
	}
	slices.SortFunc(list, func(a, b Machine) int { return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)) })
	b, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return err
	}
	return fsx.WriteFileAtomic(r.file(), b, 0o600)
}

// See registers m, or brings its name and version up to date. The same identity under another name is the same machine renamed; the
// same name with another identity is that machine installed again. Both keep the alias.
func (r Register) See(m Machine) error {
	if err := m.Valid(); err != nil {
		return err
	}
	return r.update(func(list *[]Machine) (bool, error) {
		i := slices.IndexFunc(*list, func(o Machine) bool { return o.ID == m.ID })
		if i < 0 {
			if i = slices.IndexFunc(*list, func(o Machine) bool { return strings.EqualFold(o.Name, m.Name) }); i < 0 {
				*list = append(*list, Machine{ID: m.ID, Name: m.Name, Version: m.Version})
				return true, nil
			}
		}
		cur := &(*list)[i]
		if cur.ID == m.ID && cur.Name == m.Name && cur.Version == m.Version {
			return false, nil
		}
		if !strings.EqualFold(cur.Name, m.Name) {
			former := slices.DeleteFunc(append([]string{cur.Name}, cur.Former...), func(n string) bool { return strings.EqualFold(n, m.Name) })
			cur.Former = former[:min(len(former), maxFormer)]
		}
		if cur.ID != m.ID {
			cur.Reserve = Reserve{} // installed again: whether it can still be the hub is to be checked again
		}
		cur.ID, cur.Name, cur.Version = m.ID, m.Name, m.Version
		// it may have taken the name of another machine, which is then not that one any more
		*list = slices.DeleteFunc(*list, func(o Machine) bool { return o.ID != m.ID && strings.EqualFold(o.Name, m.Name) })
		return true, nil
	})
}

// Rename gives the machine called who (as Find understands it) an alias.
func (r Register) Rename(who, alias string) (Machine, error) {
	if !aliasRe.MatchString(alias) || strings.EqualFold(alias, "hub") {
		return Machine{}, fmt.Errorf("invalid alias %q: up to 32 letters, digits, '.', '_' or '-', starting with a letter or a digit; \"hub\" always means the hub", alias)
	}
	var done Machine
	err := r.update(func(list *[]Machine) (bool, error) {
		m, ok := Find(*list, who)
		if !ok {
			return false, fmt.Errorf("no machine called %q; see them with: gitsi machines", who)
		}
		for i := range *list {
			if o := &(*list)[i]; o.ID == m.ID {
				o.Alias = alias
				done = *o
			} else if strings.EqualFold(o.Alias, alias) {
				return false, fmt.Errorf("%s is already called %q: give it another alias first", o.Name, alias)
			}
		}
		return true, nil
	})
	return done, err
}

// Forget takes the machine with that name out of the register, and frees its alias.
func (r Register) Forget(name string) error {
	return r.update(func(list *[]Machine) (bool, error) {
		m, ok := Find(*list, name)
		*list = slices.DeleteFunc(*list, func(o Machine) bool { return ok && o.ID == m.ID })
		return ok, nil
	})
}

// Find looks a machine up by its alias, its name, its identity or a name it had, in that order.
func Find(list []Machine, who string) (Machine, bool) {
	for _, is := range []func(Machine) bool{
		func(m Machine) bool { return m.Alias != "" && strings.EqualFold(m.Alias, who) },
		func(m Machine) bool { return strings.EqualFold(m.Name, who) },
		func(m Machine) bool { return m.ID == who },
		func(m Machine) bool {
			return slices.ContainsFunc(m.Former, func(n string) bool { return strings.EqualFold(n, who) })
		},
	} {
		if i := slices.IndexFunc(list, is); i >= 0 {
			return list[i], true
		}
	}
	return Machine{}, false
}

// Name turns what the user typed into the name the rest of gitsi uses, user@machine. What nobody registered stays as it is: the
// command that uses it says that it does not know it.
func (r Register) Name(who string) string {
	if who == "" {
		return who
	}
	list, err := r.List()
	if err != nil {
		return who
	}
	if m, ok := Find(list, who); ok {
		return m.Name
	}
	return who
}

// LocalID is this machine's identity: random, created the first time it is needed and kept in ~/.gitsi, outside the hub's state,
// so it stays with the machine when the hub moves.
func LocalID() (string, error) {
	cfg, err := config.Path()
	if err != nil {
		return "", err
	}
	file := filepath.Join(filepath.Dir(cfg), "machine-id")
	read := func() (string, bool) {
		b, err := fsx.ReadFileRetry(file)
		id := strings.TrimSpace(string(b))
		return id, err == nil && idRe.MatchString(id)
	}
	if id, ok := read(); ok {
		return id, nil
	}
	release, err := fsx.Lock(file+".lock", 5*time.Second)
	if err != nil {
		return "", fmt.Errorf("this machine's identity: %w", err)
	}
	defer release()
	if id, ok := read(); ok { // another process created it meanwhile
		return id, nil
	}
	b := make([]byte, 16)
	_, _ = rand.Read(b) // it never fails (crypto/rand)
	id := hex.EncodeToString(b)
	return id, fsx.WriteFileAtomic(file, []byte(id+"\n"), 0o600)
}
