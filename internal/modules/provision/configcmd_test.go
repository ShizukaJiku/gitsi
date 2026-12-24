package provision

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/module"
)

func cfgEnv(t *testing.T, role config.Role) (*module.Env, *bytes.Buffer, string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("USERPROFILE", home)
	t.Setenv("HOME", home)
	c := config.Default()
	c.Role = role
	c.Hub = config.Hub{Host: "192.0.2.3", User: "user", KeyFile: "C:/k/key"}
	c.ReposDir = "C:/Users/user/repos"
	persist(t, c)
	var out bytes.Buffer
	return &module.Env{Stdin: strings.NewReader(""), Stdout: &out, Stderr: &out, Config: c}, &out, home
}

func TestConfigShowGetPath(t *testing.T) {
	env, out, home := cfgEnv(t, config.RoleEdge)
	if err := configCmd(context.Background(), env, nil); err != nil || !strings.Contains(out.String(), `"host": "192.0.2.3"`) || !strings.Contains(out.String(), `"version": 1`) {
		t.Fatalf("%v\n%s", err, out)
	}
	out.Reset()
	if err := configCmd(context.Background(), env, []string{"get", "hub.user"}); err != nil || strings.TrimSpace(out.String()) != "user" {
		t.Fatalf("%v %q", err, out)
	}
	out.Reset()
	configCmd(context.Background(), env, []string{"path"})
	if !strings.Contains(out.String(), filepath.Join(home, ".gitsi", "config.json")) {
		t.Fatalf("%q", out)
	}
	if err := configCmd(context.Background(), env, []string{"get", "nothing"}); err == nil || !strings.Contains(err.Error(), "hub.host") {
		t.Fatalf("an unknown key must list the valid ones: %v", err)
	}
}

func TestConfigCommandUsageAndHubOnlyGet(t *testing.T) {
	env, out, _ := cfgEnv(t, config.RoleEdge)
	for _, args := range [][]string{{"get"}, {"set"}, {"set", "remote_name"}, {"unknown"}} {
		if err := configCmd(context.Background(), env, args); err == nil || !strings.Contains(err.Error(), "usage:") {
			t.Errorf("config %v error = %v, want usage", args, err)
		}
	}
	out.Reset()
	if err := configCmd(context.Background(), env, []string{"get", "home"}); err != nil || !strings.Contains(out.String(), "decided by the hub") {
		t.Fatalf("hub-only setting on edge = %q, %v", out, err)
	}
	if got := completeConfig(context.Background(), env, []string{"unknown", "anything"}); got != nil {
		t.Fatalf("unexpected completion for an unrelated command: %v", got)
	}
}

func TestConfigSetValidatesAndPersists(t *testing.T) {
	env, _, _ := cfgEnv(t, config.RoleEdge)
	ctx := context.Background()
	for _, bad := range [][]string{
		{"hub.host", "a b"}, {"hub.host", "x;y"}, {"hub.user", "a;b"}, {"hub.port", "99999"}, {"hub.port", "abc"},
		{"hub.key_file", "C:/x'; calc; '"}, {"repos_dir", "C:/a/../b"}, {"remote_name", "a b"}, {"hub.alias", "a/b"},
	} {
		if err := configCmd(ctx, env, append([]string{"set"}, bad...)); err == nil {
			t.Errorf("%v should be rejected", bad)
		}
	}
	if env.Config.Hub.Host != "192.0.2.3" || env.Config.Hub.User != "user" {
		t.Fatal("an invalid value must change nothing")
	}
	if err := configCmd(ctx, env, []string{"set", "remote_name", "bridge"}); err != nil {
		t.Fatal(err)
	}
	got, _ := config.Load()
	if got.RemoteName != "bridge" {
		t.Fatalf("it was not persisted: %+v", got)
	}
}

func TestConfigSetRefusesRole(t *testing.T) {
	env, _, _ := cfgEnv(t, config.RoleEdge)
	err := configCmd(context.Background(), env, []string{"set", "role", "hub"})
	if err == nil || !strings.Contains(err.Error(), "gitsi setup") {
		t.Fatalf("%v", err)
	}
}

// Changing the host also updates the ~/.ssh/config block: git uses that alias, not gitsi's config.
func TestConfigSetKeepsSSHConfigInSync(t *testing.T) {
	env, out, home := cfgEnv(t, config.RoleEdge)
	ssh := filepath.Join(home, ".ssh", "config")
	os.MkdirAll(filepath.Dir(ssh), 0o700)
	os.WriteFile(ssh, []byte("Host other\n    HostName 1.1.1.1\n"), 0o600)

	if err := configCmd(context.Background(), env, []string{"set", "hub.host", "10.0.0.9"}); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(ssh)
	s := string(b)
	if !strings.Contains(s, "HostName 10.0.0.9") || !strings.Contains(s, "Host other") || strings.Contains(s, "192.0.2.3") {
		t.Fatalf("the hub block must be updated without touching the rest:\n%s", s)
	}
	if !strings.Contains(out.String(), "~/.ssh/config") {
		t.Errorf("it must say it updated the ssh config: %s", out)
	}
	// idempotent: repeating does not duplicate the block
	configCmd(context.Background(), env, []string{"set", "hub.port", "2222"})
	b, _ = os.ReadFile(ssh)
	if strings.Count(string(b), "# >>> gitsi >>>") != 1 || !strings.Contains(string(b), "Port 2222") {
		t.Fatalf("%s", b)
	}
	// a value that does not affect the connection does not touch the ssh config
	before, _ := os.ReadFile(ssh)
	configCmd(context.Background(), env, []string{"set", "remote_name", "x"})
	after, _ := os.ReadFile(ssh)
	if !bytes.Equal(before, after) {
		t.Error("remote_name must not modify ~/.ssh/config")
	}
}

func TestConfigIsATopLevelCommandForBothRoles(t *testing.T) {
	for _, c := range (mod{}).Commands() {
		if c.Name == "config" {
			if c.Group != "" || c.Roles != module.Both || c.Hidden {
				t.Fatalf("%+v", c)
			}
			return
		}
	}
	t.Fatal("the config command is missing")
}

// watch's reactions are enabled with config set (all off by default).
func TestWatchSettings(t *testing.T) {
	env, _, home := cfgEnv(t, config.RoleEdge)
	dir := filepath.Join(home, "Downloads", "gitsi")
	for _, args := range [][]string{{"set", "watch.auto_update", "on"}, {"set", "watch.report", "on"}, {"set", "watch.auto_take", dir}, {"set", "watch.mirror", "on"}} {
		if err := configCmd(context.Background(), env, args); err != nil {
			t.Fatalf("%v: %v", args, err)
		}
	}
	w := env.Config.Watch
	if !w.AutoUpdate || !w.Report || w.AutoTake != dir || !w.Mirror {
		t.Fatalf("%+v", w)
	}
	if err := configCmd(context.Background(), env, []string{"set", "watch.auto_take", "relative"}); err == nil {
		t.Fatal("the folder must be a full path")
	}
	if err := configCmd(context.Background(), env, []string{"set", "watch.auto_update", "yes"}); err == nil {
		t.Fatal("only on or off")
	}
	configCmd(context.Background(), env, []string{"set", "watch.auto_take", "off"})
	if env.Config.Watch.AutoTake != "" {
		t.Fatal("off turns it off")
	}
}

func TestConfigSetClipboardAndRemainingWatchSettings(t *testing.T) {
	env, out, _ := cfgEnv(t, config.RoleEdge)
	for _, tc := range []struct {
		key, value string
	}{
		{"watch.auto_fetch", "on"},
		{"watch.notify", "on"},
		{"clip.auto", "on"},
		{"clip.max_size_mb", "12"},
	} {
		if err := setSetting(env, tc.key, tc.value); err != nil {
			t.Fatalf("set %s: %v", tc.key, err)
		}
	}
	if !env.Config.Watch.AutoFetch || !env.Config.Watch.Notify || !env.Config.Clip.Auto || env.Config.Clip.MaxSizeMB != 12 {
		t.Fatalf("values were not applied: watch=%+v clip=%+v", env.Config.Watch, env.Config.Clip)
	}
	if !strings.Contains(out.String(), "tray notifications") {
		t.Fatalf("enabling watch.notify should explain the effect: %s", out)
	}

	if err := setSetting(env, "clip.hotkey", " CTRL + SHIFT + ALT + X "); err != nil {
		t.Fatal(err)
	}
	if got := env.Config.Clip.Hotkey; got != "ctrl+shift+alt+x" {
		t.Fatalf("normalized hotkey = %q", got)
	}
	if err := setSetting(env, "clip.hotkey", config.DefaultClipHotkey); err != nil {
		t.Fatal(err)
	}
	if env.Config.Clip.Hotkey != "" {
		t.Fatalf("default hotkey should be stored as empty, got %q", env.Config.Clip.Hotkey)
	}
	for _, tc := range []struct{ key, value string }{
		{"watch.menu_hotkey", "ctrl+g"},
		{"clip.hotkey", "not-a-hotkey"},
		{"clip.max_size_mb", "0"},
		{"clip.max_size_mb", "abc"},
		{"clip.max_size_mb", "999999"},
	} {
		if err := setSetting(env, tc.key, tc.value); err == nil {
			t.Errorf("%s=%q should be rejected", tc.key, tc.value)
		}
	}
}

// With -v, config show tells where each value comes from and which GITSI_ variables are set, never a private variable's value.
func TestConfigShowVerboseExplainsEffectiveValues(t *testing.T) {
	env, out, _ := cfgEnv(t, config.RoleEdge)
	var diag bytes.Buffer
	env.Stderr, env.Verbose = &diag, true
	t.Setenv("GITSI_DEVSTACK_PARALLEL", "4")
	t.Setenv("GITSI_GATEWAY_CONTROL", "private-token")
	if err := configCmd(context.Background(), env, []string{"show"}); err != nil {
		t.Fatal(err)
	}
	d := diag.String()
	for _, want := range []string{`hub.host           "192.0.2.3"`, "file", `remote_name        "hub"`, "default", "GITSI_DEVSTACK_PARALLEL=4", "GITSI_GATEWAY_CONTROL=(set; value not shown)"} {
		if !strings.Contains(d, want) {
			t.Errorf("missing %q:\n%s", want, d)
		}
	}
	if strings.Contains(d, "private-token") || strings.Contains(d, "repos_dir") {
		t.Errorf("a private value or a hub-only key leaked:\n%s", d)
	}
	if strings.Contains(out.String(), "Effective") {
		t.Error("the explanation goes to stderr: stdout keeps only the configuration")
	}
}
