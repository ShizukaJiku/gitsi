package machines

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"regexp"
	"slices"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/fsx"
	"github.com/ShizukaJiku/gitsi/internal/ident"
	"github.com/ShizukaJiku/gitsi/internal/safe"
)

// A reserve is a machine that may become the hub (gitsi setup hub -reserve). The hub introduces the ones it logged in to, and each
// edge keeps them, with their host key, so that it recognizes the next hub even when this one is off (docs/DECISIONS.md, D52).

// Reserve is how to reach a machine as a hub and how to recognize it.
type Reserve struct {
	config.Reserve
	User    string `json:"user"`
	HostKey string `json:"host_key"` // SHA256 fingerprint
}

// MaxReserves bounds what an edge accepts from its hub.
const MaxReserves = 20

var hostKeyRe = regexp.MustCompile(`^SHA256:[A-Za-z0-9+/]{43}$`)

// Valid refuses what would later end up in ssh's arguments or on the terminal.
func (r Reserve) Valid() error {
	if err := errors.Join(safe.Host(r.Host), safe.Name("user", r.User)); err != nil {
		return err
	}
	if r.TunnelHost != "" {
		if err := safe.Host(r.TunnelHost); err != nil {
			return err
		}
	}
	if r.Port < 1 || r.Port > 65535 || !hostKeyRe.MatchString(r.HostKey) {
		return errors.New("invalid port or host key")
	}
	return nil
}

// ValidReserves checks a list the hub sent: one odd entry discards it whole.
func ValidReserves(list []Machine) bool {
	return len(list) <= MaxReserves && !slices.ContainsFunc(list, func(m Machine) bool {
		return !idRe.MatchString(m.ID) || !ident.Valid(m.Name) || m.Alias != "" && !aliasRe.MatchString(m.Alias) || m.Reserve.Valid() != nil
	})
}

// SetReserve records that the hub logged in to m as r says.
func (r Register) SetReserve(m Machine, how Reserve) error {
	if err := how.Valid(); how != (Reserve{}) && err != nil {
		return err
	}
	if err := r.See(m); err != nil {
		return err
	}
	return r.update(func(list *[]Machine) (bool, error) {
		for i := range *list {
			if (*list)[i].ID == m.ID {
				(*list)[i].Reserve = how
				return true, nil
			}
		}
		return false, errors.New("the machine is no longer registered")
	})
}

// Reserves are the machines that may become the hub, except the hub of now (this one) and the one with the identity but.
func (r Register) Reserves(but string) ([]Machine, error) {
	list, err := r.List()
	if err != nil {
		return nil, err
	}
	self, err := LocalID()
	list = slices.DeleteFunc(list, func(m Machine) bool { return m.ID == self })
	return onlyReserves(list, but), err
}

func onlyReserves(list []Machine, but string) []Machine {
	out := []Machine{}
	for _, m := range list {
		if m.Reserve != (Reserve{}) && m.ID != but && len(out) < MaxReserves {
			out = append(out, Machine{ID: m.ID, Alias: m.Alias, Name: m.Name, Reserve: m.Reserve})
		}
	}
	return out
}

func reservesFile() (string, error) {
	cfg, err := config.Path()
	return filepath.Join(filepath.Dir(cfg), "reserves.json"), err
}

// KnownReserves are the ones this edge keeps.
func KnownReserves() ([]Machine, error) {
	file, err := reservesFile()
	if err != nil {
		return nil, err
	}
	b, err := fsx.ReadFileRetry(file)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var list []Machine
	if err := json.Unmarshal(b, &list); err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	return list, nil
}

// KeepReserves makes list, from the hub, the ones this edge keeps. It returns what changed, one line each, to tell the user: a hub
// decides here which other machine the edge will trust.
func KeepReserves(list []Machine) ([]string, error) {
	if !ValidReserves(list) {
		return nil, errors.New("the hub sent an invalid list of reserves: ignored")
	}
	self, err := LocalID()
	if err != nil {
		return nil, err
	}
	list = onlyReserves(list, self)
	file, err := reservesFile()
	if err != nil {
		return nil, err
	}
	release, err := fsx.Lock(file+".lock", 5*time.Second) // watch and `gitsi machines` may do this at once
	if err != nil {
		return nil, err
	}
	defer release()
	known, err := KnownReserves()
	if err != nil {
		known = nil // a damaged file: the hub's list replaces it, and everything is told again
	}
	var news []string
	same := len(known) == len(list)
	for _, m := range list {
		i := slices.IndexFunc(known, func(o Machine) bool { return o.ID == m.ID })
		same = same && i >= 0 && known[i].Alias == m.Alias && known[i].Name == m.Name && known[i].Reserve == m.Reserve
		if i >= 0 && known[i].Reserve == m.Reserve {
			continue
		}
		what := "can become the hub"
		if i >= 0 {
			what = "can become the hub, and is reached in another way now"
			if known[i].Reserve.HostKey != m.Reserve.HostKey {
				what = "can become the hub, and has ANOTHER host key now"
			}
		}
		way := fmt.Sprintf("%s@%s:%d", m.Reserve.User, m.Reserve.Host, m.Reserve.Port)
		if m.Reserve.TunnelHost != "" {
			way += ", tunnel " + m.Reserve.TunnelHost
		}
		news = append(news, fmt.Sprintf("%s %s (%s, host key %s)", m.Label(), what, way, m.Reserve.HostKey))
	}
	for _, o := range known {
		if !slices.ContainsFunc(list, func(m Machine) bool { return m.ID == o.ID }) {
			news = append(news, o.Label()+" can no longer become the hub")
		}
	}
	if same {
		return nil, nil
	}
	b, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return nil, err
	}
	return news, fsx.WriteFileAtomic(file, b, 0o600)
}
