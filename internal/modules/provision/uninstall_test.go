package provision

import (
	"bytes"
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/layout"
	"github.com/ShizukaJiku/gitsi/internal/mailbox"
	"github.com/ShizukaJiku/gitsi/internal/module"
)

type uninstallSystem struct {
	realSystem
	scripts []string
	runs    []string
}

func (s *uninstallSystem) PowerShell(_ context.Context, script string) (string, error) {
	s.scripts = append(s.scripts, script)
	return "", nil
}
func (s *uninstallSystem) Run(_ context.Context, name string, args ...string) (string, error) {
	s.runs = append(s.runs, name+" "+strings.Join(args, " "))
	return "", nil
}

func TestUninstallHubAsksThenRemovesOnlyWhatGitsiCreated(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(root, "home")
	write := func(rel, text string) string {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	gone := []string{
		write("home/.gitsi/config.json", "{}"),
		write("home/.gitsi/mailbox/item", "x"),
		write("home/.gitsi/devstack/p/state.json", "{}"),
		write("home/.ssh/gitsi_ed25519", "key"),
		write("cache/gitsi/watch.log", "x"),
	}
	self := write("home/.gitsi/gitsi.exe", "running")
	kept := []string{
		self,
		write("home/.gitsi/repos/app.git/HEAD", "ref"),
		write("home/.gitsi/devstack/p/worktrees/app/mine.txt", "x"),
		write("home/.gitsi/hub-1/devstack/p/worktrees/app/mine.txt", "x"), // set aside by setup move -finish
		write("home/.ssh/id_ed25519", "mine"),
	}
	sshConfig := write("home/.ssh/config", "Host other\n    User me\n"+blockStart+"\nHost gitsi-hub\n"+blockEnd+"\n")
	sshd := write("pd/ssh/sshd_config", "# --- gitsi (other wording) ---\nPort 22\n") // a block written by another version
	write("pd/ssh/sshd_config.gitsi.bak", "original\n")

	keys := write("pd/ssh/administrators_authorized_keys", "ssh-ed25519 AAAA gitsi\r\nssh-ed25519 BBBB me@pc\r\n")

	cfg := config.Default()
	cfg.Role = config.RoleHub
	sys := &uninstallSystem{}
	logon := 0
	u := uninstaller{
		cfg: cfg, home: home, cache: filepath.Join(root, "cache"), programData: filepath.Join(root, "pd"), self: self, sys: sys,
		removeLogon:      func() error { logon++; return nil },
		removeCompletion: func(context.Context) error { return nil },
	}
	var out bytes.Buffer
	env := &module.Env{Stdin: strings.NewReader("\n"), Stdout: &out, Stderr: &out, Config: cfg}
	untouched := func(why string) {
		t.Helper()
		if _, err := os.Stat(gone[0]); err != nil || len(sys.scripts) != 0 || logon != 0 {
			t.Fatalf("%s must change nothing", why)
		}
	}

	if err := u.run(context.Background(), env, true, true); err != nil {
		t.Fatal(err)
	}
	untouched("-dry-run")
	if err := u.run(context.Background(), env, false, true); err == nil {
		t.Fatal("a hub needs administrator rights")
	}
	untouched("without administrator rights it")
	u.admin = true
	if err := u.run(context.Background(), env, false, false); err == nil {
		t.Fatal("the default answer is no")
	}
	untouched("a refusal")

	env.Stdin = strings.NewReader("y\n")
	if err := u.run(context.Background(), env, false, false); err != nil {
		t.Fatal(err)
	}
	for _, p := range gone {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Errorf("%s must be removed: %v", p, err)
		}
	}
	for _, p := range kept {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("%s must be kept: %v", p, err)
		}
	}
	read := func(p string) string {
		b, err := fs.ReadFile(os.DirFS(filepath.Dir(p)), filepath.Base(p))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	if got := read(sshConfig); got != "Host other\n    User me\n" {
		t.Errorf("ssh config: %q", got)
	}
	if got := read(sshd); got != "original\n" {
		t.Errorf("sshd_config: %q", got)
	}
	if _, err := os.Stat(sshd + ".gitsi.bak"); !os.IsNotExist(err) {
		t.Errorf("the restored backup must go, or a later uninstall restores it again: %v", err)
	}
	if got := read(keys); got != "ssh-ed25519 BBBB me@pc\r\n" {
		t.Errorf("authorized keys: %q", got)
	}
	if want := "icacls " + keys + " /inheritance:r /grant SYSTEM:F /grant *S-1-5-32-544:F"; !slices.Contains(sys.runs, want) {
		t.Errorf("the rewritten keys file must stay restricted: %q", sys.runs)
	}
	if !strings.Contains(strings.Join(sys.scripts, " "), filepath.Join(home, ".gitsi", "bin")) {
		t.Error("an install under .gitsi/bin must leave the PATH too")
	}
	if logon != 1 || !strings.Contains(strings.Join(sys.scripts, "\n"), "Stop-Service sshd") {
		t.Errorf("logon entry and sshd must be handled: %d", logon)
	}
}

// A hub home the user chose may hold a bin folder of the user's: uninstall removes only the gitsi it published there.
func TestUninstallHubKeepsTheUsersBinFolder(t *testing.T) {
	root := t.TempDir()
	tools := filepath.Join(root, "tools")
	mine := filepath.Join(tools, "bin", "mine.exe")
	published := filepath.Join(tools, "bin", "windows-amd64", "gitsi.exe")
	for _, p := range []string{mine, published} {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil || os.WriteFile(p, []byte("x"), 0o600) != nil {
			t.Fatal(err)
		}
	}
	cfg := config.Default()
	cfg.Role, cfg.Home = config.RoleHub, filepath.ToSlash(tools)
	u := uninstaller{
		cfg: cfg, home: filepath.Join(root, "home"), cache: filepath.Join(root, "cache"), programData: filepath.Join(root, "pd"),
		self: filepath.Join(root, "gitsi.exe"), sys: &uninstallSystem{}, admin: true,
		removeLogon: func() error { return nil }, removeCompletion: func(context.Context) error { return nil },
	}
	var out bytes.Buffer
	env := &module.Env{Stdin: strings.NewReader("y\n"), Stdout: &out, Stderr: &out, Config: cfg}
	if err := u.run(context.Background(), env, false, false); err != nil {
		t.Fatalf("%v\n%s", err, &out)
	}
	if _, err := os.Stat(mine); err != nil {
		t.Fatalf("the user's file must stay: %v\n%s", err, &out)
	}
	if _, err := os.Stat(filepath.Dir(published)); !os.IsNotExist(err) {
		t.Fatalf("gitsi's published binary and its folder must go: %v\n%s", err, &out)
	}
}

// An edge that was the hub, or may be it, holds repos too: the copy, and what was set aside because no other machine has it.
func TestUninstallKeepsTheReposOfAReserve(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(root, "home")
	head := filepath.Join(home, ".gitsi", "repos.before-20260101-000000.000", "app.git", "HEAD")
	if err := os.MkdirAll(filepath.Dir(head), 0o755); err != nil || os.WriteFile(head, []byte("ref"), 0o600) != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	u := uninstaller{
		cfg: cfg, home: home, cache: filepath.Join(root, "cache"), self: filepath.Join(root, "gitsi.exe"), sys: &uninstallSystem{}, admin: true,
		removeLogon: func() error { return nil }, removeCompletion: func(context.Context) error { return nil },
	}
	var out bytes.Buffer
	env := &module.Env{Stdin: strings.NewReader("y\n"), Stdout: &out, Stderr: &out, Config: cfg}
	if err := u.run(context.Background(), env, false, false); err != nil {
		t.Fatalf("%v\n%s", err, &out)
	}
	if _, err := os.Stat(head); err != nil {
		t.Fatalf("the repos must stay: %v\n%s", err, &out)
	}
}

// The hub's folders of a reserve are in the home it chose, with the private values of the projects, whatever its role is now.
func TestUninstallRemovesTheHubsFoldersOfAReserve(t *testing.T) {
	root := t.TempDir()
	place := filepath.Join(root, "place")
	const aside = ".before-20260101-000000.000"
	write := func(rel string) string {
		p := filepath.Join(place, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil || os.WriteFile(p, []byte("x"), 0o600) != nil {
			t.Fatal(err)
		}
		return p
	}
	var gone, kept []string
	for _, rel := range []string{"devstack.reserve/shop/private/shop.json", "devstack" + aside + "/shop/private/shop.json", "devstack.reserve" + aside + "/shop/private/shop.json",
		"mailbox" + aside + "/inbox/x/data", "before-move/20260101-000000/devstack/shop/private/shop.json", "machines/machines.json", layout.BinaryName} {
		gone = append(gone, write(rel))
	}
	for _, rel := range []string{"mine.txt", "repos.reserve/app.git/HEAD", "repos" + aside + "/app.git/HEAD", "devstack" + aside + "/shop/worktrees/app/mine.txt"} {
		kept = append(kept, write(rel))
	}
	cfg := config.Default()
	cfg.Home = filepath.ToSlash(place)
	u := uninstaller{
		cfg: cfg, home: filepath.Join(root, "home"), cache: filepath.Join(root, "cache"), self: filepath.Join(root, "gitsi.exe"), sys: &uninstallSystem{}, admin: true,
		removeLogon: func() error { return nil }, removeCompletion: func(context.Context) error { return nil },
	}
	var out bytes.Buffer
	env := &module.Env{Stdin: strings.NewReader("y\n"), Stdout: &out, Stderr: &out, Config: cfg}
	if err := u.run(context.Background(), env, false, false); err != nil {
		t.Fatalf("%v\n%s", err, &out)
	}
	for _, p := range gone {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Errorf("%s must go: %v", p, err)
		}
	}
	for _, p := range kept {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("%s must stay: %v", p, err)
		}
	}
}

// setup hub -user may have admitted another user: uninstall removes the keys of that one too.
func TestUninstallHubRemovesTheKeysOfTheAdmittedUser(t *testing.T) {
	t.Setenv("USERNAME", "builder")
	cfgPath := filepath.Join("pd", "ssh", "sshd_config")
	keys := AuthorizedKeysPath(false, "pd", "user2")
	sys := &fakeSystem{files: map[string]string{cfgPath: "# --- gitsi (x) ---\nAllowUsers user2\n", keys: keyA + "\nssh-ed25519 BBBB me@pc\n"}}
	list, _ := uninstaller{programData: "pd", home: "home", sys: sys}.hubSteps()
	for _, s := range list {
		if err := s.do(t.Context()); err != nil {
			t.Fatalf("%s: %v", s.what, err)
		}
	}
	if got := sys.files[keys]; got != "ssh-ed25519 BBBB me@pc\n" {
		t.Errorf("authorized keys: %q", got)
	}
	if want := "icacls " + keys + " /inheritance:r /grant SYSTEM:F /grant user2:F"; !slices.Contains(sys.runs, want) {
		t.Errorf("the keys file must stay its user's: %q", sys.runs)
	}
}

// While sshd runs it keeps gitsi's configuration: the one from before may accept passwords.
func TestUninstallHubKeepsItsConfigurationWhileSSHDRuns(t *testing.T) {
	cfgPath := filepath.Join("pd", "ssh", "sshd_config")
	const ours = "# --- gitsi (x) ---\n"
	sys := &failingSystem{fakeSystem: &fakeSystem{files: map[string]string{cfgPath: ours, cfgPath + ".gitsi.bak": "PasswordAuthentication yes\n"}}, failPS: "Stop-Service sshd"}
	list, _ := uninstaller{programData: "pd", home: "home", sys: sys}.hubSteps()
	failed := 0
	for _, s := range list {
		if s.do(t.Context()) != nil {
			failed++
		}
	}
	if sys.files[cfgPath] != ours || failed != 2 {
		t.Errorf("%d failed, sshd_config = %q", failed, sys.files[cfgPath])
	}
}

// What waits for the hub is only here, so the list says that it goes, before anything is deleted.
func TestUninstallNamesWhatWasNotSent(t *testing.T) {
	home := t.TempDir()
	cfg := config.Default()
	cfg.Role = config.RoleEdge
	u := uninstaller{userOnly: true, cfg: cfg, home: home, cache: filepath.Join(home, "cache"), sys: &uninstallSystem{}}
	list := func() string {
		var out bytes.Buffer
		if err := u.run(t.Context(), &module.Env{Stdout: &out, Stderr: &out, Config: cfg}, true, false); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	if out := list(); strings.Contains(out, "not sent") {
		t.Fatalf("nothing waits: %s", out)
	}
	st := &mailbox.Store{Root: filepath.Join(home, ".gitsi", "unsent")}
	for _, name := range []string{"notes.txt", "plan.txt"} {
		if _, err := st.AddFor(mailbox.Outbox, "file", "", name, strings.NewReader("x"), "", nil); err != nil {
			t.Fatal(err)
		}
	}
	if out := list(); !strings.Contains(out, "not sent") || !strings.Contains(out, "notes.txt") || !strings.Contains(out, "gitsi send -queued") {
		t.Fatalf("it must name what is lost: %s", out)
	}
}
