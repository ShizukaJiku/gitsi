package agentcmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/hubop"
	"github.com/ShizukaJiku/gitsi/internal/install"
	"github.com/ShizukaJiku/gitsi/internal/layout"
	"github.com/ShizukaJiku/gitsi/internal/module"
	"github.com/ShizukaJiku/gitsi/internal/procx"
	"github.com/ShizukaJiku/gitsi/internal/winps"
)

// installHub is a hub that shares the file at path, and "downloads" by copying it.
type installHub struct {
	fakeSSH
	answer  agentBinary
	content string
	fetches int
}

func (h *installHub) Call(ctx context.Context, _ string, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	return 0, hubop.Serve(ctx, stdin, stdout, stderr, func(string) (hubop.Handler, error) {
		return func(context.Context, json.RawMessage, func(hubop.Event)) (any, error) { return h.answer, nil }, nil
	})
}

func (h *installHub) Fetch(_ context.Context, _, local string) error {
	h.fetches++
	return os.WriteFile(local, []byte(h.content), 0o600)
}

func withHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("USERPROFILE", home)
	t.Setenv("HOME", home)
	// without the agent this machine may have, but with powershell.exe
	t.Setenv("PATH", filepath.Join(os.Getenv("SystemRoot"), "System32", "WindowsPowerShell", "v1.0"))
	return home
}

func askHub(name, goos string) (agentBinary, error) {
	raw, _ := json.Marshal(agentArgs{Name: name, OS: goos, Arch: runtime.GOARCH})
	v, err := hubAgent(context.Background(), nil, raw, nil)
	b, _ := v.(agentBinary)
	return b, err
}

func TestHubSharesOnlyItsInstalledAgents(t *testing.T) {
	withHome(t)
	if _, err := askHub("claude", runtime.GOOS); err == nil || !strings.Contains(err.Error(), "not installed on the hub") {
		t.Fatal(err)
	}
	p, _ := localAgent("claude")
	_ = os.MkdirAll(filepath.Dir(p), 0o755)
	if err := os.WriteFile(p, []byte("agent"), 0o755); err != nil {
		t.Fatal(err)
	}
	b, err := askHub("claude", runtime.GOOS)
	if err != nil || b.Size != 5 || len(b.SHA256) != 64 || !strings.HasSuffix(b.Path, "/.local/bin/"+filepath.Base(p)) {
		t.Fatalf("%+v %v", b, err)
	}
	for _, name := range []string{"", "git", "../claude", p} {
		if _, err := askHub(name, runtime.GOOS); err == nil {
			t.Errorf("%q was shared", name)
		}
	}
	if _, err := askHub("claude", "plan9"); err == nil || !strings.Contains(err.Error(), "plan9") {
		t.Fatal(err)
	}
}

func TestInstall(t *testing.T) {
	withHome(t)
	if runtime.GOOS == "windows" {
		old := pathKey
		pathKey = fmt.Sprintf(`HKCU:\Software\gitsi-test-agent-%d`, os.Getpid())
		t.Cleanup(func() {
			_ = procx.Background(winps.Command(context.Background(), "-NoProfile", "-Command", "Remove-Item -LiteralPath '"+pathKey+"' -Recurse -Force -ErrorAction SilentlyContinue")).Run()
			pathKey = old
		})
	}
	oldTry := tryAgent
	var runs error
	tryAgent = func(_ context.Context, p string) (string, error) {
		if filepath.Ext(p) != filepath.Ext(os.Args[0]) && runtime.GOOS == "windows" {
			t.Errorf("%s cannot be run", p)
		}
		return "9.9 (Agent)", runs
	}
	t.Cleanup(func() { tryAgent = oldTry })

	h := &installHub{}
	publish := func(content string) {
		src := filepath.Join(t.TempDir(), "f")
		_ = os.WriteFile(src, []byte(content), 0o600)
		sum, err := install.FileSHA256(src)
		if err != nil {
			t.Fatal(err)
		}
		h.content, h.answer = content, agentBinary{Path: "C:/Users/h/.local/bin/claude.exe", SHA256: sum, Size: int64(len(content))}
	}
	cfg := config.Default()
	cfg.Policy.AllowEgress = true
	run := func() (string, error) {
		out := &buffer{}
		env := &module.Env{Config: cfg, Transport: h, Stdin: strings.NewReader(""), Stdout: out, Stderr: out, HubOps: module.IndexHubOps(mod{}.HubOps()),
			LayoutFn: func(context.Context) (layout.Layout, error) { return layout.Layout{Binary: "C:/hub/gitsi.exe"}, nil }}
		err := installCmd(context.Background(), env, []string{"claude"})
		return out.String(), err
	}
	local, _ := localAgent("claude")
	installed := func() string { b, _ := os.ReadFile(local); return string(b) }

	if _, err := lookProgram("claude"); err == nil || !strings.Contains(err.Error(), "gitsi agent install claude") {
		t.Fatalf("a missing agent must say how to get it: %v", err)
	}
	publish("one")
	if out, err := run(); err != nil || installed() != "one" || !strings.Contains(out, "9.9 (Agent)") || !strings.Contains(out, "gitsi agent chat -- claude") {
		t.Fatalf("%v %s", err, out)
	}
	if p, err := lookProgram("claude"); err != nil || p != local {
		t.Fatalf("the terminal that was already open must find it: %q %v", p, err)
	}
	if out, err := run(); err != nil || h.fetches != 1 || !strings.Contains(out, "already the hub's") {
		t.Fatalf("%v %d %s", err, h.fetches, out)
	}

	// whatever goes wrong, the one that was there stays
	publish("two")
	h.content = "tampered"
	if _, err := run(); err == nil || !strings.Contains(err.Error(), "hash") || installed() != "one" {
		t.Fatalf("%v %q", err, installed())
	}
	publish("two")
	runs = errors.New("blocked")
	if _, err := run(); err == nil || !strings.Contains(err.Error(), "does not run") || installed() != "one" {
		t.Fatalf("%v %q", err, installed())
	}
	runs = nil
	h.answer.Path = "C:/x;calc"
	if _, err := run(); err == nil || installed() != "one" {
		t.Fatalf("%v %q", err, installed())
	}
	publish("two")
	if _, err := run(); err != nil || installed() != "two" {
		t.Fatalf("%v %q", err, installed())
	}
	if left, _ := os.ReadDir(filepath.Dir(local)); len(left) != 1 {
		t.Fatalf("leftovers: %v", left)
	}

	cfg.Policy.AllowEgress = false
	if _, err := run(); err == nil {
		t.Fatal("without egress it must not ask the hub")
	}
}

func TestInstallUsage(t *testing.T) {
	env, _, _ := hubEnv()
	for _, args := range [][]string{nil, {"codex"}, {"claude", "x"}} {
		if err := installCmd(context.Background(), env, args); err == nil || !strings.Contains(err.Error(), "usage") {
			t.Errorf("%q: %v", args, err)
		}
	}
}
