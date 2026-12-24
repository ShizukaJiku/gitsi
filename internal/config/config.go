// Package config stores gitsi's user configuration and policy.
package config

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/ShizukaJiku/gitsi/internal/fault"
	"github.com/ShizukaJiku/gitsi/internal/fsx"
	"github.com/ShizukaJiku/gitsi/internal/safe"
)

// Role is the side this binary runs on.
type Role string

const (
	RoleEdge Role = "edge" // edge: only consumes (starts every connection)
	RoleHub  Role = "hub"  // hub: serves (repos, mailbox, services)
)

// Hub describes how to reach the hub from the edge.
type Hub struct {
	Host string `json:"host"`
	User string `json:"user"`
	Port int    `json:"port,omitempty"`
	// KeyFile is the private key this machine logs in with; also on the hub, to the reserves (empty: ~/.ssh/gitsi_ed25519).
	KeyFile string `json:"key_file,omitempty"`
	// PrevKeyFile is the key used before 'setup key': it stays registered on the hub until 'setup key -retire-old'.
	PrevKeyFile string `json:"prev_key_file,omitempty"`
	Alias       string `json:"alias,omitempty"` // alias in ~/.ssh/config used by git (default "gitsi-hub")
	// OS is the hub's system as its greeting announced it to setup edge ("windows", "linux"...); empty before 2.0, when every
	// hub ran Windows. It chooses how commands are started in the hub's shell.
	OS string `json:"os,omitempty"`
	// Addresses are all of the hub's when it moves between networks; Host is the one in use.
	Addresses []string `json:"addresses,omitempty"`
	// TunnelHost and TunnelCommand are another way to the same hub, used when none of its addresses answers: a host name and the
	// command OpenSSH runs to reach it (ProxyCommand, with its %h and %p). The hub is still recognized by the host key known_hosts
	// has for Host. Only this edge's configuration sets them, never something the hub announces.
	TunnelHost    string `json:"tunnel_host,omitempty"`
	TunnelCommand string `json:"tunnel_command,omitempty"`
	// Pairing is another value each time a person names another hub. A hub followed to another machine keeps it: that tells one change
	// from the other.
	Pairing string `json:"pairing,omitempty"`
}

// Tunneled says whether a tunnel is configured.
func (h Hub) Tunneled() bool { return h.TunnelHost != "" && h.TunnelCommand != "" }

// SameHub says whether o is the same hub with the same login, whatever address each one uses.
func (h Hub) SameHub(o Hub) bool {
	known := h.Host == o.Host || slices.Contains(h.Addresses, o.Host) || slices.Contains(o.Addresses, h.Host)
	return known && h.User == o.User && cmp.Or(h.Port, 22) == cmp.Or(o.Port, 22) && h.KeyFile == o.KeyFile
}

// HostAlias returns the SSH alias git uses to reach the hub.
func (h Hub) HostAlias() string {
	if h.Alias != "" {
		return h.Alias
	}
	return "gitsi-hub"
}

// Validate checks the values that end up in ssh's arguments and in ~/.ssh/config, with the same rules as setup and 'gitsi config
// set'. config.json may be edited by hand, so the edge checks again before connecting. It is not done in Load: an invalid value
// must not block the very commands that fix it.
func (h Hub) Validate() error {
	if err := safe.Host(h.Host); err != nil {
		return fmt.Errorf("hub.host: %w", err)
	}
	for _, a := range h.Addresses {
		if err := safe.Host(a); err != nil {
			return fmt.Errorf("hub.addresses: %w", err)
		}
	}
	if err := safe.Name("user", h.User); err != nil {
		return fmt.Errorf("hub.user: %w", err)
	}
	if h.Alias != "" {
		if err := safe.Name("alias", h.Alias); err != nil {
			return fmt.Errorf("hub.alias: %w", err)
		}
	}
	if h.Port < 0 || h.Port > 65535 {
		return fmt.Errorf("hub.port: invalid port: %d (0-65535)", h.Port)
	}
	for key, v := range map[string]string{"hub.key_file": h.KeyFile, "hub.prev_key_file": h.PrevKeyFile} {
		if err := ValidKeyPath(v); err != nil {
			return fmt.Errorf("%s: %w", key, err)
		}
	}
	if h.TunnelHost != "" {
		if err := safe.Host(h.TunnelHost); err != nil {
			return fmt.Errorf("hub.tunnel_host: %w", err)
		}
	}
	if err := ValidTunnelCommand(h.TunnelCommand); err != nil {
		return fmt.Errorf("hub.tunnel_command: %w", err)
	}
	return nil
}

// maxTunnelCommand bounds the command: it is one line of ~/.ssh/config and one argument of ssh.
const maxTunnelCommand = 1024

// ValidTunnelCommand refuses what would let the value become more than one ssh_config line: a line break starts another option,
// or another Host. Half a tunnel is not refused, it is simply not used (Tunneled).
func ValidTunnelCommand(c string) error {
	switch {
	case len(c) > maxTunnelCommand:
		return fmt.Errorf("longer than %d characters", maxTunnelCommand)
	case strings.IndexFunc(c, unicode.IsControl) >= 0:
		return errors.New("it cannot hold line breaks or other control characters")
	case strings.TrimSpace(c) != c:
		return errors.New("it cannot start or end with spaces")
	}
	return nil
}

// Service is a hub service the edge sees on 127.0.0.1 through a local tunnel (-L).
type Service struct {
	Name       string `json:"name"`
	RemotePort int    `json:"remote_port"`
	LocalPort  int    `json:"local_port"`
}

// Policy enables sensitive features. Everything is off by default except Git.
type Policy struct {
	AllowSend      bool `json:"allow_send"`
	AllowTake      bool `json:"allow_take"`
	AllowServices  bool `json:"allow_services"`
	AllowExec      bool `json:"allow_exec"`
	AllowClip      bool `json:"allow_clip"`
	AllowGateway   bool `json:"allow_gateway,omitempty"`
	AllowAgentExec bool `json:"allow_agent_exec,omitempty"`
	AllowEgress    bool `json:"allow_egress,omitempty"`
	Audit          bool `json:"audit"`
}

// SchemaVersion is the version of the config.json format. Raising it requires a migration in Load.
const SchemaVersion = 1

// Config is the content of ~/.gitsi/config.json.
type Config struct {
	// Version of the format.
	Version int  `json:"version"`
	Role    Role `json:"role"`
	Hub     Hub  `json:"hub"`
	// HubAddresses are the addresses of the hubs this machine used before (Hub.Addresses), by host key: a hub that comes back is looked
	// for on all of them.
	HubAddresses map[string][]string `json:"hub_addresses,omitempty"`
	// Home and ReposDir are decided by the HUB (in its own configuration) and announced to the edge in the protocol greeting;
	// the edge never configures them. Empty = defaults (see internal/layout). Unused on an edge.
	Home     string `json:"home,omitempty"`
	ReposDir string `json:"repos_dir,omitempty"`
	// RemoteName is the name of the remote that points to the bridge (hub) in the edge's repos.
	RemoteName string    `json:"remote_name"`
	Services   []Service `json:"services,omitempty"`
	Policy     Policy    `json:"policy"`
	Watch      Watch     `json:"watch"`
	Clip       Clip      `json:"clip"`
	Mirror     Mirror    `json:"mirror"`
	// Providers are the edge owner's named commands that a devstack target may ask the edge to serve (gitsi provider add). The
	// hub never supplies one.
	Providers map[string][]string `json:"providers,omitempty"`
	Agent     Agent               `json:"agent,omitzero"`
	// Edges are, on the hub, the machines `setup hub` admitted.
	Edges []Edge `json:"edges,omitempty"`
	// Reserve is set on an edge that `setup hub -reserve` left ready to become the hub.
	Reserve Reserve `json:"reserve,omitzero"`
	// Mailbox is, on the hub, how it serves the mailbox to every machine.
	Mailbox Mailbox `json:"mailbox,omitzero"`
}

// Mailbox is decided by the hub, so every machine agrees.
type Mailbox struct {
	// Shared: what any machine sends reaches every other one (or those given with -to), and each takes it for itself.
	Shared bool `json:"shared,omitempty"`
}

// Reserve is how the other machines reach this one, as `setup hub -reserve` checked it.
type Reserve struct {
	Host       string `json:"host"`
	Port       int    `json:"port"`
	TunnelHost string `json:"tunnel_host,omitempty"`
}

// Edge says which authorized key and firewall addresses belong to one edge, so that it can be listed and removed on its own.
type Edge struct {
	Name      string   `json:"name"`      // user@machine, as it declares itself, or the name given to setup hub
	Addresses []string `json:"addresses"` // what the firewall admits for it
	Key       string   `json:"key"`       // SHA256 fingerprint of its public key
}

// Agent holds, on the hub, the hosts it reaches for an agent that runs on an edge (gitsi agent host add).
type Agent struct {
	Hosts []string `json:"hosts,omitempty"`
}

// Watch holds the automatic reactions of 'gitsi watch' on the edge (all off by default; docs/WATCH.md) and the tray's hotkey.
type Watch struct {
	AutoUpdate bool   `json:"auto_update,omitempty"` // install the new version the hub publishes on its own
	AutoTake   string `json:"auto_take,omitempty"`   // folder to receive whatever arrives in the outbox ("" = no)
	Report     bool   `json:"report,omitempty"`      // leave each reaction's result in the hub's inbox
	AutoFetch  bool   `json:"auto_fetch,omitempty"`  // git fetch the repo of watch's folder when it changes on the bridge
	Notify     bool   `json:"notify,omitempty"`      // show devstack and proxy notices as tray notifications (watch -tray)
	Mirror     bool   `json:"mirror,omitempty"`      // keep the origin mirrors (Config.Mirror) up to date while watch runs
	MenuHotkey string `json:"menu_hotkey,omitempty"` // opens the tray menu, on both machines; "" = DefaultMenuHotkey
}

// DefaultMenuHotkey opens the tray menu.
const DefaultMenuHotkey = "ctrl+shift+alt+g"

// MenuHotkeyOrDefault returns the configured hotkey or the default one.
func (w Watch) MenuHotkeyOrDefault() string { return cmp.Or(w.MenuHotkey, DefaultMenuHotkey) }

// Mirror lists the origin branches this edge keeps mirrored on the bridge. Only the edge decides it: the hub never supplies
// or changes a URL to follow.
type Mirror struct {
	Repos []MirrorRepo `json:"repos,omitempty"`
}

// MirrorRepo is one bridge repo and the origin branches mirrored into it.
type MirrorRepo struct {
	Name     string   `json:"name"`     // the bridge repo
	URL      string   `json:"url"`      // the origin, as git understands it (safe.GitURL)
	Branches []string `json:"branches"` // exact branch names
}

// Validate checks the list before it is used, like Hub.Validate: config.json may be edited by hand, and it is not done in Load so
// that an invalid value does not block the commands that fix it. Names are compared without case: on Windows the bare repos and
// loose refs are files, and "App" and "app" would be the same one.
func (m Mirror) Validate() error {
	repos := map[string]bool{}
	for _, r := range m.Repos {
		if err := safe.Name("mirror repo", r.Name); err != nil {
			return err
		}
		if repos[strings.ToLower(r.Name)] {
			return fmt.Errorf("mirror %s: the repo is listed twice", r.Name)
		}
		repos[strings.ToLower(r.Name)] = true
		if err := safe.GitURL(r.URL); err != nil {
			return fmt.Errorf("mirror %s: %w", r.Name, err)
		}
		if len(r.Branches) == 0 {
			return fmt.Errorf("mirror %s: no branch to follow", r.Name)
		}
		branches := map[string]bool{}
		for _, b := range r.Branches {
			if err := safe.Branch(b); err != nil {
				return fmt.Errorf("mirror %s: %w", r.Name, err)
			}
			if branches[strings.ToLower(b)] {
				return fmt.Errorf("mirror %s: branch %s is listed twice", r.Name, b)
			}
			branches[strings.ToLower(b)] = true
		}
	}
	return nil
}

// Clip tunes the clipboard shared between hub and edge while watch runs (docs/CLIP.md). It also needs the clip policy.
type Clip struct {
	Hotkey    string `json:"hotkey,omitempty"`      // sends what is copied; "" = DefaultClipHotkey
	Auto      bool   `json:"auto,omitempty"`        // send every copy on its own, not only on the hotkey
	MaxSizeMB int    `json:"max_size_mb,omitempty"` // largest item sent or accepted; 0 = DefaultClipMaxSizeMB
}

// Clip defaults and limits.
const (
	DefaultClipHotkey    = "ctrl+shift+alt+c"
	DefaultClipMaxSizeMB = 20
	// MaxClipSizeMB caps clip.max_size_mb: an item is held in memory while it travels.
	MaxClipSizeMB = 256
)

// HotkeyOrDefault returns the configured hotkey or the default one.
func (c Clip) HotkeyOrDefault() string {
	if c.Hotkey == "" {
		return DefaultClipHotkey
	}
	return c.Hotkey
}

// MaxBytes returns the size limit in bytes (the default when unset, never above MaxClipSizeMB).
func (c Clip) MaxBytes() int64 {
	mb := c.MaxSizeMB
	if mb <= 0 {
		mb = DefaultClipMaxSizeMB
	}
	return int64(min(mb, MaxClipSizeMB)) << 20
}

// Default returns a safe configuration: edge role, closed policy, audit on.
func Default() *Config {
	return &Config{Version: SchemaVersion, Role: RoleEdge, RemoteName: "hub", Policy: Policy{Audit: true}}
}

// Path returns the path of the configuration file.
func Path() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".gitsi", "config.json"), nil
}

// Load reads the configuration; when it does not exist it returns Default().
func Load() (*Config, error) {
	p, err := Path()
	if err != nil {
		return nil, err
	}
	b, err := fsx.ReadFileRetry(p) // another gitsi process may be replacing it (Save) right now
	if errors.Is(err, os.ErrNotExist) {
		return Default(), nil
	}
	if err != nil {
		return nil, err
	}
	c := Default()
	c.Version = 0 // to detect a file without "version"
	// Windows PowerShell 5.1 and some editors put a byte order mark in front of UTF-8
	if err := json.Unmarshal(bytes.TrimPrefix(b, []byte{0xef, 0xbb, 0xbf}), c); err != nil {
		return nil, fmt.Errorf("invalid config (%s): %w", p, err)
	}
	switch {
	case c.Version == 0: // no "version": gitsi did not write it
		return nil, fault.New(fault.NotConfigured,
			fmt.Sprintf("the configuration (%s) has no version: gitsi did not write it", p),
			"set this machine up again: gitsi setup edge ... (edge) or gitsi setup hub ... (hub)")
	case c.Version > SchemaVersion:
		return nil, fault.New(fault.NotConfigured,
			fmt.Sprintf("the configuration (%s) was created by a newer gitsi (format %d; this one understands up to %d)", p, c.Version, SchemaVersion),
			"update gitsi: gitsi update")
	}
	return c, nil
}

// Update changes the configuration on disk: under a lock between processes it reads the file again, applies fn and saves the
// result, which is also left in c. It is the only way to save: a command saving the whole copy it loaded at the start would
// bring back the old value of whatever another process changed meanwhile. fn must not wait on the network or the user: other
// gitsi processes wait for it.
func (c *Config) Update(fn func(*Config) error) error {
	p, err := Path()
	if err != nil {
		return err
	}
	release, err := fsx.Lock(p+".lock", 10*time.Second)
	if errors.Is(err, fsx.ErrLocked) {
		return fmt.Errorf("another gitsi process is changing the configuration (%s): try again", p)
	}
	if err != nil {
		return err
	}
	defer release()
	fresh, err := Load()
	if err != nil {
		return err
	}
	if err := fn(fresh); err != nil {
		return err
	}
	if err := fresh.save(); err != nil {
		return err
	}
	*c = *fresh
	return nil
}

// save writes the configuration atomically: to its own temporary file, then renamed over the target. Even if two gitsi processes
// save at once or power is lost, a reader sees either the old or the new version, never a mix or a half-written file.
func (c *Config) save() error {
	c.Version = SchemaVersion
	p, err := Path()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	if old := unknownSettings(p); len(old) > 0 {
		more, err := json.MarshalIndent(old, "", "  ")
		if err != nil {
			return err
		}
		b = append(append(b[:len(b)-len("\n}")], ','), more[len("{"):]...)
	}
	return fsx.WriteFileAtomic(p, b, 0o600)
}

// unknownSettings are the ones in the file that this gitsi does not know: a newer one wrote them, and they must be there when it
// comes back.
func unknownSettings(p string) map[string]json.RawMessage {
	b, err := fsx.ReadFileRetry(p)
	if err != nil {
		return nil
	}
	var all map[string]json.RawMessage
	if json.Unmarshal(bytes.TrimPrefix(b, []byte{0xef, 0xbb, 0xbf}), &all) != nil {
		return nil
	}
	for f := range reflect.TypeFor[Config]().Fields() {
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		maps.DeleteFunc(all, func(k string, _ json.RawMessage) bool { return strings.EqualFold(k, name) }) // as json reads them
	}
	return all
}

// Exists reports whether a configuration file exists (that is, whether this machine was set up).
func Exists() bool {
	p, err := Path()
	if err != nil {
		return false
	}
	_, err = os.Stat(p)
	return err == nil
}

// ValidKeyPath refuses a private key's path that ~/.ssh/config or a remote command could not carry.
func ValidKeyPath(p string) error {
	if strings.ContainsAny(p, "'\"`;\r\n") {
		return fmt.Errorf("invalid key path: %q (without quotes, backticks, semicolons or line breaks)", p)
	}
	return nil
}
