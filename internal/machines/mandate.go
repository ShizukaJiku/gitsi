package machines

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/fsx"
)

// Mandate is which machine is the hub, as far as this one knows. The term grows by one each time the hub changes, so of two answers
// the one with the greater term is the later one (docs/DECISIONS.md, D53).
type Mandate struct {
	Term int     `json:"term"`
	Hub  Machine `json:"hub"` // only its identity, when nobody said how to reach it
}

// maxTerm keeps a broken or hostile answer from using up the numbers.
const maxTerm = 1 << 30

// Valid says whether m tells where the hub is.
func (m Mandate) Valid() bool {
	return m.Term > 0 && m.Term < maxTerm && ValidReserves([]Machine{m.Hub})
}

func mandateFile() (string, error) {
	cfg, err := config.Path()
	return filepath.Join(filepath.Dir(cfg), "mandate.json"), err
}

// KnownMandate is the one this machine keeps; the zero value (term 0) when the hub never changed.
func KnownMandate() (Mandate, error) {
	var m Mandate
	file, err := mandateFile()
	if err != nil {
		return m, err
	}
	b, err := fsx.ReadFileRetry(file)
	if errors.Is(err, fs.ErrNotExist) {
		return m, nil
	}
	if err != nil {
		return m, err
	}
	if err := json.Unmarshal(b, &m); err != nil {
		return Mandate{}, fmt.Errorf("%s: %w", file, err)
	}
	return m, nil
}

// KeepMandate saves m when it is later than the one known, and says whether it did.
func KeepMandate(m Mandate) (bool, error) {
	if m.Term <= 0 || m.Term >= maxTerm || !idRe.MatchString(m.Hub.ID) {
		return false, errors.New("invalid mandate")
	}
	file, err := mandateFile()
	if err != nil {
		return false, err
	}
	release, err := fsx.Lock(file+".lock", 5*time.Second)
	if err != nil {
		return false, err
	}
	defer release()
	known, err := KnownMandate()
	if err != nil || m.Term <= known.Term {
		return false, err
	}
	if m.Hub.ID == known.Hub.ID && m.Hub.Reserve.Host == "" { // it only announced its term: the way to it stays
		m.Hub = known.Hub
	}
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return false, err
	}
	return true, fsx.WriteFileAtomic(file, b, 0o600)
}

// ForgetHub drops what this machine knows of its hub's mandate and reserves: it was paired with a hub by hand, whose terms may have
// nothing to do with the ones before.
func ForgetHub() error {
	var errs []error
	for _, name := range []func() (string, error){mandateFile, reservesFile} {
		file, err := name()
		if err == nil {
			err = os.Remove(file)
		}
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// Elsewhere is what a machine that is not the hub answers to one that takes it for it: where the hub is, when it knows.
func Elsewhere(cfg *config.Config) (Mandate, bool) {
	if cfg.Role == config.RoleHub {
		return Mandate{}, false
	}
	m, err := KnownMandate()
	if err != nil || !m.Valid() {
		return Mandate{}, false
	}
	self, err := LocalID()
	return m, err == nil && m.Hub.ID != self
}

// MovedMessage is Elsewhere for a person, and for an edge too old to follow it.
func (m Mandate) MovedMessage() string {
	return fmt.Sprintf("this machine is no longer the hub: it is %s now (%s@%s)", m.Hub.Label(), m.Hub.Reserve.User, m.Hub.Reserve.Host)
}
