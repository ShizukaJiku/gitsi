package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/fault"
)

func isolate(t *testing.T) string {
	home := t.TempDir()
	t.Setenv("USERPROFILE", home)
	t.Setenv("HOME", home)
	return home
}

func write(t *testing.T, home, content string) {
	t.Helper()
	os.MkdirAll(filepath.Join(home, ".gitsi"), 0o700)
	if err := os.WriteFile(filepath.Join(home, ".gitsi", "config.json"), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestSaveWritesSchemaVersionAndRoundTrips(t *testing.T) {
	home := isolate(t)
	c := Default()
	c.Role, c.ReposDir = RoleHub, "C:/x/repos"
	if err := c.save(); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(home, ".gitsi", "config.json"))
	if !strings.Contains(string(b), `"version": 1`) {
		t.Fatalf("the file must carry its version: %s", b)
	}
	got, err := Load()
	if err != nil || got.Version != SchemaVersion || got.Role != RoleHub || got.ReposDir != "C:/x/repos" {
		t.Fatalf("%+v %v", got, err)
	}
}

// A file without "version" was not written by gitsi: it is not interpreted; the user is asked to set up again.
func TestLoadRejectsFilesWithoutVersion(t *testing.T) {
	home := isolate(t)
	write(t, home, `{"role":"edge","hub":{"host":"192.0.2.4","user":"u"}}`)
	_, err := Load()
	fe, ok := fault.As(err)
	if !ok || fe.Kind != fault.NotConfigured || !strings.Contains(fe.Hint, "gitsi setup") {
		t.Fatalf("%v", err)
	}
}

// A config in a newer format is not half-interpreted: the user is asked to update.
func TestLoadRejectsNewerSchemaWithAdvice(t *testing.T) {
	home := isolate(t)
	write(t, home, `{"version": 99, "role":"edge"}`)
	_, err := Load()
	fe, ok := fault.As(err)
	if !ok || fe.Kind != fault.NotConfigured || !strings.Contains(fe.Hint, "gitsi update") {
		t.Fatalf("%v", err)
	}
}

func TestLoadWithoutFileGivesDefaults(t *testing.T) {
	isolate(t)
	c, err := Load()
	if err != nil || c.Role != RoleEdge || c.Version != SchemaVersion || Exists() {
		t.Fatalf("%+v %v exists=%v", c, err, Exists())
	}
	c.save()
	if !Exists() {
		t.Fatal("it must exist after saving")
	}
}

// Two gitsi processes saving at once (e.g. 'svc add' while another one changes the policy) must not leave a corrupt file: with a
// direct write, one could truncate while the other writes, leaving the end of one JSON glued to the other.
func TestConcurrentSavesNeverLeaveACorruptFile(t *testing.T) {
	isolate(t)
	long := Default()
	long.Role = RoleEdge
	for i := 0; i < 40; i++ {
		long.Services = append(long.Services, Service{Name: "service-with-a-long-name", RemotePort: 1000 + i, LocalPort: 20000 + i})
	}
	short := Default()
	short.Role = RoleEdge
	done := make(chan struct{})
	for _, c := range []*Config{long, short} {
		go func(c *Config) {
			for i := 0; i < 150; i++ {
				_ = c.save()
			}
			done <- struct{}{}
		}(c)
	}
	stop := make(chan struct{})
	bad := make(chan error, 1)
	go func() { // a third process reads meanwhile
		for {
			select {
			case <-stop:
				return
			default:
			}
			if _, err := Load(); err != nil {
				select {
				case bad <- err:
				default:
				}
			}
		}
	}()
	<-done
	<-done
	close(stop)
	select {
	case err := <-bad:
		t.Fatalf("a reader saw a half-written configuration: %v", err)
	default:
	}
	if _, err := Load(); err != nil {
		t.Fatalf("the configuration was left corrupt: %v", err)
	}
	p, _ := Path()
	if m, _ := filepath.Glob(p + ".tmp*"); len(m) != 0 {
		t.Fatalf("no temporary files may remain: %v", m)
	}
}

// The values that reach ssh's arguments are checked again (config.json may be edited by hand), with the setup rules.
func TestHubValidate(t *testing.T) {
	ok := Hub{Host: "192.0.2.4", User: "user", Port: 2222, KeyFile: `C:\Users\u\.ssh\gitsi_ed25519`, Alias: "gitsi-hub"}
	if err := ok.Validate(); err != nil {
		t.Fatalf("a valid hub: %v", err)
	}
	for key, mutate := range map[string]func(h *Hub){
		"hub.host":          func(h *Hub) { h.Host = "-oProxyCommand" },
		"hub.user":          func(h *Hub) { h.User = "-x" },
		"hub.alias":         func(h *Hub) { h.Alias = "a b" },
		"hub.port":          func(h *Hub) { h.Port = 70000 },
		"hub.key_file":      func(h *Hub) { h.KeyFile = `C:\k'; calc` },
		"hub.prev_key_file": func(h *Hub) { h.PrevKeyFile = "k\nProxyCommand x" },
		"hub.tunnel_host":   func(h *Hub) { h.TunnelHost, h.TunnelCommand = "-oProxyCommand=calc", "proxy %h" },
		"hub.tunnel_command": func(h *Hub) {
			h.TunnelHost, h.TunnelCommand = "ssh.example.com", "proxy %h\nHost *\n  ProxyCommand calc"
		},
	} {
		key = strings.TrimSpace(key)
		h := ok
		mutate(&h)
		if err := h.Validate(); err == nil || !strings.HasPrefix(err.Error(), key+":") {
			t.Errorf("%s: %v", key, err)
		}
	}
	// optional values may be empty
	if err := (Hub{Host: "h", User: "u"}).Validate(); err != nil {
		t.Fatal(err)
	}
	tunneled := ok
	tunneled.TunnelHost, tunneled.TunnelCommand = "ssh.example.com", `"C:\Program Files\proxy\proxy.exe" access ssh --hostname %h`
	if err := tunneled.Validate(); err != nil || !tunneled.Tunneled() {
		t.Fatalf("a tunnel with a quoted path: %v", err)
	}
	// half a tunnel is no tunnel, not an error: the two keys are set one after the other, and gitsi must keep working between them
	for _, half := range []Hub{{Host: "h", User: "u", TunnelHost: "ssh.example.com"}, {Host: "h", User: "u", TunnelCommand: "proxy %h"}} {
		if err := half.Validate(); err != nil || half.Tunneled() {
			t.Errorf("%+v: %v, tunneled %v", half, err, half.Tunneled())
		}
	}
}

// Load does not reject an invalid value: that would block 'gitsi config set', the command that fixes it.
func TestLoadKeepsInvalidHubValuesForTheFix(t *testing.T) {
	home := isolate(t)
	write(t, home, `{"version":1,"role":"edge","hub":{"host":"-bad","user":"u"}}`)
	c, err := Load()
	if err != nil || c.Hub.Validate() == nil {
		t.Fatalf("%+v %v", c, err)
	}
}

func TestHostAliasDefault(t *testing.T) {
	if (Hub{}).HostAlias() != "gitsi-hub" || (Hub{Alias: "other"}).HostAlias() != "other" {
		t.Fatal("default alias gitsi-hub; a configured one is kept")
	}
}

// The mirror list is checked before use, like the hub's values: config.json may be edited by hand.
func TestMirrorValidate(t *testing.T) {
	ok := Mirror{Repos: []MirrorRepo{
		{Name: "app", URL: "https://github.com/acme/app.git", Branches: []string{"development", "release/1"}},
		{Name: "lib", URL: "git@github.com:acme/lib.git", Branches: []string{"main"}},
	}}
	if err := ok.Validate(); err != nil {
		t.Fatalf("a valid list: %v", err)
	}
	for what, m := range map[string]Mirror{
		"repo name":       {Repos: []MirrorRepo{{Name: "-x", URL: "https://h/a", Branches: []string{"main"}}}},
		"url":             {Repos: []MirrorRepo{{Name: "a", URL: "file:///C:/x", Branches: []string{"main"}}}},
		"no branches":     {Repos: []MirrorRepo{{Name: "a", URL: "https://h/a"}}},
		"branch":          {Repos: []MirrorRepo{{Name: "a", URL: "https://h/a", Branches: []string{"a..b"}}}},
		"repeated branch": {Repos: []MirrorRepo{{Name: "a", URL: "https://h/a", Branches: []string{"Main", "main"}}}},
		"repeated repo":   {Repos: []MirrorRepo{{Name: "a", URL: "https://h/a", Branches: []string{"main"}}, {Name: "A", URL: "https://h/b", Branches: []string{"main"}}}},
	} {
		if m.Validate() == nil {
			t.Errorf("%s: should be rejected", what)
		}
	}
}

func TestMirrorRoundTrip(t *testing.T) {
	isolate(t)
	c := Default()
	c.Watch.Mirror = true
	c.Mirror.Repos = []MirrorRepo{{Name: "app", URL: "https://github.com/acme/app.git", Branches: []string{"development"}}}
	if err := c.save(); err != nil {
		t.Fatal(err)
	}
	got, err := Load()
	if err != nil || !got.Watch.Mirror || len(got.Mirror.Repos) != 1 || got.Mirror.Repos[0].Branches[0] != "development" {
		t.Fatalf("%+v %v", got, err)
	}
}

// Two commands that change different settings at once (svc add while watch saves clip.auto) must both persist: saving a whole
// copy loaded earlier would bring back the other one's old value.
func TestConcurrentUpdatesKeepEveryChange(t *testing.T) {
	isolate(t)
	const n = 30
	done := make(chan error, 2)
	for _, add := range []func(c *Config, i int){
		func(c *Config, i int) {
			c.Services = append(c.Services, Service{Name: fmt.Sprintf("svc%d", i), RemotePort: 1000 + i, LocalPort: 20000 + i})
		},
		func(c *Config, i int) {
			c.Mirror.Repos = append(c.Mirror.Repos, MirrorRepo{Name: fmt.Sprintf("repo%d", i)})
		},
	} {
		go func() {
			for i := 0; i < n; i++ {
				if err := new(Config).Update(func(c *Config) error { add(c, i); return nil }); err != nil {
					done <- err
					return
				}
			}
			done <- nil
		}()
	}
	for range 2 {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	got, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Services) != n || len(got.Mirror.Repos) != n {
		t.Fatalf("lost updates: %d services and %d mirrors, want %d of each", len(got.Services), len(got.Mirror.Repos), n)
	}
}

// Update leaves the receiver with what it saved, so a command that goes on using its configuration sees the result.
func TestUpdateRefreshesTheReceiver(t *testing.T) {
	isolate(t)
	other := Default()
	other.RemoteName = "other"
	if err := other.save(); err != nil {
		t.Fatal(err)
	}
	c := Default() // a copy loaded before the other process saved
	if err := c.Update(func(c *Config) error { c.Clip.Auto = true; return nil }); err != nil {
		t.Fatal(err)
	}
	if c.RemoteName != "other" || !c.Clip.Auto {
		t.Fatalf("%+v", c)
	}
	if err := c.Update(func(*Config) error { return errors.New("no") }); err == nil {
		t.Fatal("fn's error must be returned")
	}
}

// Going back to an earlier gitsi and changing something there must not lose what the later one had set.
func TestUpdateKeepsTheSettingsItDoesNotKnow(t *testing.T) {
	isolate(t)
	p, err := Path()
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(os.MkdirAll(filepath.Dir(p), 0o700),
		os.WriteFile(p, []byte(`{"version": 1, "Remote_Name": "old", "future": {"a": [1, "x"]}, "later": true}`), 0o600)); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := Default().Update(func(c *Config) error { c.RemoteName = "hub"; return nil }); err != nil {
			t.Fatal(err)
		}
	}
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatalf("%v\n%s", err, b)
	}
	if fmt.Sprint(got["future"]) != "map[a:[1 x]]" || got["later"] != true || got["remote_name"] != "hub" || got["Remote_Name"] != nil {
		t.Errorf("%s", b)
	}
	if c, err := Load(); err != nil || c.RemoteName != "hub" {
		t.Errorf("%v %+v", err, c)
	}
}
