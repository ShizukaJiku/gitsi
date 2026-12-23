package e2e

import (
	"bytes"
	"encoding/json"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/machines"
	"github.com/ShizukaJiku/gitsi/internal/modules/provision"
	"github.com/ShizukaJiku/gitsi/internal/procx"
	"github.com/ShizukaJiku/gitsi/internal/transport"
)

// TestHubLostAndBackThroughRealOpenSSH loses a hub and brings it back with the real binary and git over a real sshd, the one of the
// reserve: the periodic copy, `move here -force`, and the lost hub that stands down and becomes an edge of the new one. A move by
// agreement stops the sshd service of the hub, so only the unit tests do it.
func TestHubLostAndBackThroughRealOpenSSH(t *testing.T) {
	portS, key, spare := os.Getenv("GITSI_E2E_SSH_PORT"), os.Getenv("GITSI_E2E_SSH_KEY"), os.Getenv("GITSI_E2E_SSH_HUBHOME")
	if portS == "" || key == "" || spare == "" {
		t.Skip("requires the disposable OpenSSH server from scripts/e2e-ssh.ps1")
	}
	port, _ := strconv.Atoi(portS)
	user, first := os.Getenv("USERNAME"), t.TempDir()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.RemoveAll(filepath.Join(spare, ".gitsi"))) // what another test left in the disposable profile
	t.Cleanup(func() { _ = os.RemoveAll(filepath.Join(spare, ".gitsi")) })

	silent, err := net.Listen("tcp", "127.0.0.1:0") // the port of a hub that is off
	must(err)
	off := silent.Addr().(*net.TCPAddr).Port
	must(silent.Close())

	bin := filepath.Join(t.TempDir(), "gitsi.exe")
	buildGitsi(t, bin)
	for home, cfg := range map[string]map[string]any{
		first: {"version": 1, "role": "hub", "policy": map[string]any{"audit": true}},
		spare: {"version": 1, "role": "edge", "reserve": map[string]any{"host": "127.0.0.1", "port": port}, "policy": map[string]any{"audit": true},
			"hub": map[string]any{"host": "127.0.0.1", "user": user, "port": off, "key_file": key}},
	} {
		data, _ := json.Marshal(cfg)
		must(errors.Join(os.MkdirAll(filepath.Join(home, ".gitsi"), 0o700), os.MkdirAll(filepath.Join(home, ".ssh"), 0o700)))
		must(os.WriteFile(filepath.Join(home, ".gitsi", "config.json"), data, 0o600))
		exe, err := os.ReadFile(bin)
		must(err)
		must(os.WriteFile(filepath.Join(home, ".gitsi", "gitsi.exe"), exe, 0o700))
	}
	for name, as := range map[string]string{key: "gitsi_ed25519", key + ".pub": "gitsi_ed25519.pub"} {
		data, err := os.ReadFile(name)
		must(err)
		file := filepath.Join(first, ".ssh", as)
		must(os.WriteFile(file, data, 0o600))
		// the ssh of Windows refuses a key that others may read, and the temporary folder lets them
		out, err := procx.Background(exec.Command("icacls", file, "/inheritance:r", "/grant:r", user+":F")).CombinedOutput()
		if err != nil {
			t.Fatalf("icacls: %v %s", err, out)
		}
	}
	run := func(home, name string, args ...string) (string, error) {
		cmd := exec.Command(name, args...)
		cmd.Env = append(os.Environ(), "USERPROFILE="+home, "HOME="+home, "GIT_AUTHOR_NAME=a", "GIT_AUTHOR_EMAIL=a@example.com", "GIT_COMMITTER_NAME=a", "GIT_COMMITTER_EMAIL=a@example.com")
		var out bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &out
		err := procx.Background(cmd).Run()
		return out.String(), err
	}
	ok := func(home, name string, args ...string) string {
		t.Helper()
		out, err := run(home, name, args...)
		if err != nil {
			t.Fatalf("%s %v: %v\n%s", filepath.Base(name), args, err, out)
		}
		return out
	}
	commit := func(home, repo, text string) string { // a commit on develop of a bare repo
		t.Helper()
		tree := strings.TrimSpace(ok(home, "git", "--git-dir", repo, "write-tree"))
		id := strings.TrimSpace(ok(home, "git", "--git-dir", repo, "commit-tree", tree, "-m", text))
		ok(home, "git", "--git-dir", repo, "update-ref", "refs/heads/develop", id)
		return id
	}
	develop := func(home, repo string) string {
		t.Helper()
		return strings.TrimSpace(ok(home, "git", "--git-dir", repo, "rev-parse", "refs/heads/develop"))
	}
	as := func(home string, fn func()) { // in this process, on the machine whose profile is home
		saved := map[string]string{"USERPROFILE": os.Getenv("USERPROFILE"), "HOME": os.Getenv("HOME")}
		for k := range saved {
			_ = os.Setenv(k, home)
		}
		defer func() {
			for k, v := range saved {
				_ = os.Setenv(k, v)
			}
		}()
		fn()
	}

	// The hub knows the reserve, as `setup hub -reserve` leaves it.
	var id string
	as(spare, func() { id, err = machines.LocalID() })
	must(err)
	line, err := provision.SystemScanner(t.Context(), "127.0.0.1", port)
	must(err)
	_, blob, _ := strings.Cut(line, " ")
	host, err := provision.Fingerprint(blob)
	must(err)
	again := func() { // the next copy is due
		t.Helper()
		as(first, func() {
			cfg, err := config.Load()
			must(err)
			reg := machines.Of(cfg)
			must(reg.SetReserve(machines.Machine{ID: id, Name: user + "@SPARE"}, machines.Reserve{Reserve: config.Reserve{Host: "127.0.0.1", Port: port}, User: user, HostKey: host}))
			must(reg.KeepCopy(id, func(c *machines.Copy) { *c = machines.Copy{} }))
		})
	}
	api := filepath.Join(first, ".gitsi", "repos", "api.git")
	ok(first, "git", "init", "-q", "--bare", "-b", "develop", api)
	copied := commit(first, api, "copied")
	again()
	ok(first, bin, "__copy-reserves")
	if got := develop(spare, filepath.Join(spare, ".gitsi", "repos.reserve", "api.git")); got != copied {
		t.Fatalf("the copy has %s, want %s", got, copied)
	}

	// The hub is lost with a commit that was not copied.
	own := commit(first, api, "only on the first hub")
	t.Log("\n" + ok(spare, bin, "move", "here", "-force", "-yes"))
	now := filepath.Join(spare, ".gitsi", "repos", "api.git")
	if got := develop(spare, now); got != copied {
		t.Fatalf("the new hub has %s, want %s", got, copied)
	}
	later := commit(spare, now, "on the new hub")

	// It is back: the first copy that is due finds the other one, and it stands down.
	again()
	ok(first, bin, "__copy-reserves")
	as(first, func() {
		cfg, err := config.Load()
		must(err)
		if cfg.Role != config.RoleEdge || cfg.Hub.Host != "127.0.0.1" || cfg.Hub.Port != port {
			t.Fatalf("the first hub: %+v", cfg)
		}
	})
	aside, _ := filepath.Glob(filepath.Join(first, ".gitsi", "repos.before-*", "api.git"))
	if len(aside) != 1 || develop(first, aside[0]) != own {
		t.Fatalf("what only the first hub had: %v", aside)
	}
	if got := develop(spare, now); got != later {
		t.Fatalf("the new hub has %s, want %s", got, later)
	}
	out, _ := run(first, bin, "status") // as an edge, through that sshd; its code depends on features that are off
	if !strings.Contains(out, "answers") || !strings.Contains(out, "repos.before-") {
		t.Errorf("status:\n%s", out)
	}
	if out := ok(first, bin, "repo", "list"); !strings.Contains(out, "api") {
		t.Errorf("repo list:\n%s", out)
	}

	// The shell of a machine that accepts connections (`gitsi connect`, which needs a terminal), with the host key it is known by.
	var shell, errb bytes.Buffer
	s := &transport.SSHExec{Host: "127.0.0.1", User: user, Port: port, KeyFile: key, KnownHosts: filepath.Join(first, ".ssh", "known_hosts")}
	if code, err := s.Shell(t.Context(), strings.NewReader("exit 7\r\n"), &shell, &errb); err != nil || code != 7 {
		t.Errorf("shell: %d %v\n%s%s", code, err, shell.String(), errb.String())
	}
}
