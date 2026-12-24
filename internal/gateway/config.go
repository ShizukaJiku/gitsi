package gateway

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/ShizukaJiku/gitsi/internal/fsx"
)

const maxEntries = 64

var identifier = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,62}$`)

type endpoint struct {
	Address  string `json:"address,omitempty"`
	Edge     string `json:"edge,omitempty"`
	Target   string `json:"target,omitempty"`
	Revision uint64 `json:"revision,omitempty"`
}

type listener struct {
	Port     int      `json:"port"`
	Network  string   `json:"network"`
	Consumer string   `json:"consumer"`
	Active   string   `json:"active"`
	Local    endpoint `json:"local"`
	Remote   endpoint `json:"edge"`
}

type target struct {
	Address  string `json:"address"`
	Consumer string `json:"consumer"`
}

type configuration struct {
	Listeners map[string]listener `json:"listeners,omitempty"`
	Targets   map[string]target   `json:"targets,omitempty"`
}

type state struct {
	Current uint64                   `json:"current_revision"`
	History map[uint64]configuration `json:"history"`
	Draft   *configuration           `json:"draft,omitempty"`
	Trusted map[string]string        `json:"trusted_edges,omitempty"`
}

type network struct {
	Bind   netip.Addr   `json:"bind"`
	Source netip.Prefix `json:"source"`
}

func loadNetworks(raw string) (map[string]network, error) {
	networks := map[string]network{}
	if raw != "" {
		if err := json.Unmarshal([]byte(raw), &networks); err != nil || networks == nil {
			return nil, errors.New("invalid GITSI_GATEWAY_NETWORKS JSON")
		}
	}
	if _, exists := networks["loopback"]; exists {
		return nil, errors.New("loopback is a reserved network")
	}
	for name, entry := range networks {
		if !identifier.MatchString(name) || !entry.Bind.IsValid() || entry.Bind.IsUnspecified() ||
			entry.Bind.IsMulticast() || entry.Bind.IsLoopback() || !entry.Source.Contains(entry.Bind) ||
			entry.Source.Bits() == 0 {
			return nil, fmt.Errorf("network %q needs a specific bind address inside its client subnet", name)
		}
		for other, candidate := range networks {
			if other != name && entry.Source.Overlaps(candidate.Source) {
				return nil, fmt.Errorf("networks %q and %q have overlapping client subnets", name, other)
			}
		}
	}
	networks["loopback"] = network{netip.MustParseAddr("127.0.0.1"), netip.MustParsePrefix("127.0.0.1/32")}
	return networks, nil
}

func empty() configuration {
	return configuration{Listeners: map[string]listener{}, Targets: map[string]target{}}
}

func loadState(path string) (state, error) {
	s := state{History: map[uint64]configuration{}, Trusted: map[string]string{}}
	data, err := fsx.ReadFileRetry(path) // a build reads it while the gateway saves it
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return s, err
	}
	if err := json.Unmarshal(data, &s); err != nil {
		return s, err
	}
	if s.History == nil || s.Trusted == nil {
		return s, errors.New("invalid gateway state")
	}
	if s.Current != 0 {
		if _, ok := s.History[s.Current]; !ok {
			return s, errors.New("gateway active revision is missing")
		}
	}
	return s, nil
}

func (s state) active() configuration {
	return s.History[s.Current]
}

func copyConfig(source configuration) configuration {
	dest := empty()
	for name, entry := range source.Listeners {
		dest.Listeners[name] = entry
	}
	for name, entry := range source.Targets {
		dest.Targets[name] = entry
	}
	return dest
}

func (s state) editable() configuration {
	if s.Draft != nil {
		return copyConfig(*s.Draft)
	}
	return copyConfig(s.active())
}

// maxRevisions is how many of the latest configuration revisions are kept, besides the older ones the targets still need.
const maxRevisions = 50

// offered returns the revisions in which the active target name took a value it is still offered with, oldest first, and the
// revision that ends the search: a deletion or a change of consumer withdraws the earlier ones. It walks the revisions kept.
func (s state) offered(name string) (revisions []uint64, stop uint64) {
	current := s.active().Targets[name]
	kept := slices.Sorted(maps.Keys(s.History))
	for i := len(kept) - 1; i >= 0; i-- {
		stop = kept[i]
		dest := s.History[stop].Targets[name]
		if stop == 0 || dest.Address == "" || dest.Consumer != current.Consumer || len(revisions) == 1024 {
			break
		}
		if i == 0 || dest != s.History[kept[i-1]].Targets[name] {
			revisions = append(revisions, stop)
		}
	}
	slices.Reverse(revisions)
	return revisions, stop
}

// publish makes cfg the active configuration, as a new revision, and drops the old revisions nothing needs. The one that ends
// each target's search stays: without it, what it withdrew would be offered again.
func (s state) publish(cfg configuration) state {
	history := make(map[uint64]configuration, len(s.History)+1)
	for revision, old := range s.History {
		history[revision] = old
	}
	s.Current++
	history[s.Current], s.History, s.Draft = cfg, history, nil
	needed := map[uint64]bool{}
	for name := range cfg.Targets {
		revisions, stop := s.offered(name)
		for _, revision := range append(revisions, stop) {
			needed[revision] = true
		}
	}
	maps.DeleteFunc(history, func(revision uint64, _ configuration) bool {
		return revision+maxRevisions <= s.Current && !needed[revision]
	})
	return s
}

func (s state) save(path string) error {
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	return fsx.WriteFileAtomic(path, append(data, '\n'), 0600)
}

func addressOK(address string) bool {
	host, port, err := net.SplitHostPort(address)
	n, numberErr := strconv.Atoi(port)
	if err != nil || numberErr != nil || n < 1 || n > 65535 {
		return false
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		return !ip.IsUnspecified() && !ip.IsMulticast()
	}
	if len(host) > 253 {
		return false
	}
	for label := range strings.SplitSeq(strings.TrimSuffix(host, "."), ".") {
		if !identifier.MatchString(label) || len(label) > 63 || strings.Contains(label, "_") || strings.HasSuffix(label, "-") {
			return false
		}
	}
	return true
}

func bindAddress(entry listener, networks map[string]network) string {
	return net.JoinHostPort(networks[entry.Network].Bind.String(), strconv.Itoa(entry.Port))
}

func validate(cfg configuration, edge bool, networks map[string]network) error {
	if len(cfg.Listeners) > maxEntries || len(cfg.Targets) > maxEntries {
		return errors.New("too many gateway entries")
	}
	if edge {
		if len(cfg.Listeners) != 0 {
			return errors.New("edge configurations may only define targets")
		}
		for name, entry := range cfg.Targets {
			if !identifier.MatchString(name) || !identifier.MatchString(entry.Consumer) || !addressOK(entry.Address) {
				return fmt.Errorf("invalid target %q: provide a dial address and consumer", name)
			}
		}
		return nil
	}
	if len(cfg.Targets) != 0 {
		return errors.New("hub configurations may only define listeners")
	}
	bound := make(map[string]bool)
	consumers := make(map[string]string)
	for name, entry := range cfg.Listeners {
		if !identifier.MatchString(name) || !identifier.MatchString(entry.Consumer) || entry.Port < 1 || entry.Port > 65535 {
			return fmt.Errorf("invalid listener %q", name)
		}
		if _, ok := networks[entry.Network]; !ok {
			return fmt.Errorf("unknown network %q", entry.Network)
		}
		// Devstack targets share the proxy's client subnet. Each listener
		// still checks that subnet and grants its own target on the edge.
		if !devstackOwned(name, entry) {
			if previous := consumers[entry.Network]; previous != "" && previous != entry.Consumer {
				return fmt.Errorf("network %q must be dedicated to a single consumer", entry.Network)
			}
			consumers[entry.Network] = entry.Consumer
		}
		addr := bindAddress(entry, networks)
		if bound[addr] {
			// two projects with a dependency of the same name derive the same port for it
			return fmt.Errorf("duplicate listener address %s: another listener of this gateway uses it (in a devstack, stop the other project or give the dependency another port in devstack.yml)", addr)
		}
		bound[addr] = true
		if entry.Active != "local" && entry.Active != "edge" {
			return fmt.Errorf("invalid active profile for %q", name)
		}
		if (entry.Local.Address != "" || entry.Active == "local") && !addressOK(entry.Local.Address) {
			return fmt.Errorf("listener %q needs a valid local address when the local profile is configured", name)
		}
		if !identifier.MatchString(entry.Remote.Edge) ||
			!identifier.MatchString(entry.Remote.Target) || entry.Remote.Revision == 0 {
			return fmt.Errorf("listener %q needs an edge, target and revision", name)
		}
	}
	return nil
}

// Options configure a gateway process. Directories and control addresses are local to its machine.
type Options struct {
	Directory string
	Control   string
	Listen    string
	Networks  string
	Edge      bool
	ID        string
	// Who is, on an edge, the machine it runs on (user@machine): the hub shows it as the edge serving a destination, since ID is
	// a key's fingerprint.
	Who          string
	Token        string
	IdentityFile string
	Allowed      func() bool
	// OwnPort says that Control comes from the edge's ID (a project's gateway), so no setting changes it.
	OwnPort bool
	// Providers are, on an edge, the destinations it answers itself, keyed by the loopback address their target declares.
	// Nothing listens on those addresses.
	Providers map[string]http.Handler
}

// LocalOptions locates the private CLI control endpoint and state directory.
func LocalOptions() (Options, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return Options{}, err
	}
	directory := os.Getenv("GITSI_GATEWAY_DIR")
	if directory == "" {
		directory = filepath.Join(home, ".gitsi", "gateway")
	}
	control := os.Getenv("GITSI_GATEWAY_CONTROL")
	if control == "" {
		control = "127.0.0.1:9182"
	}
	host, _, err := net.SplitHostPort(control)
	ip, ipErr := netip.ParseAddr(host)
	if err != nil || ipErr != nil || !ip.IsLoopback() || !addressOK(control) {
		return Options{}, errors.New("GITSI_GATEWAY_CONTROL must be a loopback IP and port")
	}
	return Options{Directory: directory, Control: control, Networks: os.Getenv("GITSI_GATEWAY_NETWORKS")}, nil
}
