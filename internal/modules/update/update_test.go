package update

import (
	"bytes"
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
	"time"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/hubop"
	"github.com/ShizukaJiku/gitsi/internal/install"
	"github.com/ShizukaJiku/gitsi/internal/layout"
	"github.com/ShizukaJiku/gitsi/internal/module"
	"github.com/ShizukaJiku/gitsi/internal/transport"
)

// The edge asks for the gitsi of its own system and downloads it from where the hub says, not from a path it configures.
func TestEdgeFetchesItsPlatformsBinaryFromWhereTheHubSaysIt(t *testing.T) {
	env, _, self, ft := setup(t, "stale", "fresh")
	ft.path = "D:/other/place/bin/x-y/gitsi.exe"
	if err := apply(context.Background(), env, ft, self, false); err != nil {
		t.Fatal(err)
	}
	if ft.asked != (binaryArgs{OS: runtime.GOOS, Arch: runtime.GOARCH}) || ft.fetched != ft.path {
		t.Fatalf("asked %+v, fetched %q", ft.asked, ft.fetched)
	}
}

// fakeT is a hub that answers update.binary with a file of the given hash and content (no hash: it publishes none).
type fakeT struct {
	hash    string
	content string
	path    string // where the hub says the binary is
	size    int64  // size the hub reports; 0 = content's
	asked   binaryArgs
	fetched string
}

func (f *fakeT) Call(_ context.Context, _ string, stdin io.Reader, stdout, _ io.Writer) (int, error) {
	var req hubop.Request
	if err := json.NewDecoder(stdin).Decode(&req); err != nil || req.Op != binaryOp {
		return 1, fmt.Errorf("unexpected request %q: %v", req.Op, err)
	}
	json.Unmarshal(req.Args, &f.asked)
	resp := hubop.Response{V: hubop.Version, OK: f.hash != ""}
	if f.hash == "" {
		resp.Error = &hubop.Error{Code: hubop.CodeFailed, Message: "the hub publishes no gitsi for this system"}
	} else {
		size := f.size
		if size == 0 {
			size = int64(len(f.content))
		}
		p := f.path
		if p == "" {
			p = "C:/Users/user/.gitsi/bin/windows-amd64/gitsi.exe"
		}
		resp.Result, _ = json.Marshal(binaryResult{Path: p, SHA256: strings.ToUpper(f.hash), Size: size})
	}
	return 0, json.NewEncoder(stdout).Encode(resp)
}
func (f *fakeT) Run(context.Context, string) (transport.Result, error) {
	return transport.Result{}, errors.New("update sends no script to the hub")
}
func (f *fakeT) Stream(context.Context, string) (transport.Stream, error) { return nil, nil }
func (f *fakeT) Forward(context.Context, []transport.Forward) (transport.Tunnel, error) {
	return nil, nil
}
func (f *fakeT) Fetch(_ context.Context, remote, local string) error {
	f.fetched = remote
	return os.WriteFile(local, []byte(f.content), 0o755)
}

func setup(t *testing.T, cur, remote string) (*module.Env, *bytes.Buffer, string, *fakeT) {
	dir := t.TempDir()
	self := filepath.Join(dir, "gitsi.exe")
	checkBinary = func(string) error { return nil } // the downloads here are text, not executables
	t.Cleanup(func() { checkBinary = checkPlatform })
	if err := os.WriteFile(self, []byte(cur), 0o755); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "x")
	if err := os.WriteFile(p, []byte(remote), 0o644); err != nil {
		t.Fatal(err)
	}
	h, _ := install.FileSHA256(p)
	ft := &fakeT{hash: h, content: remote}
	var out bytes.Buffer
	cfg := config.Default()
	env := &module.Env{Stdout: &out, Stderr: &out, Config: cfg, Transport: ft, HubOps: module.IndexHubOps(mod{}.HubOps())}
	env.LayoutFn = func(context.Context) (layout.Layout, error) {
		return layout.ForHub(&config.Config{ReposDir: "C:/Users/user/repos"}, "C:/Users/user"), nil
	}
	return env, &out, self, ft
}

func TestApplyReplaces(t *testing.T) {
	env, _, self, ft := setup(t, "stale", "fresh")
	if err := apply(context.Background(), env, ft, self, false); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(self); string(b) != "fresh" {
		t.Fatalf("it was not replaced: %q", b)
	}
	if left, _ := filepath.Glob(self + ".new*"); len(left) != 0 {
		t.Fatal("the temporary file remained")
	}
}

func TestApplyUpToDateAndCheck(t *testing.T) {
	env, out, self, ft := setup(t, "same", "same")
	if err := apply(context.Background(), env, ft, self, false); err != nil || !strings.Contains(out.String(), "up to date") {
		t.Fatalf("%v %s", err, out)
	}
	env, out, self, ft = setup(t, "stale", "fresh")
	if err := apply(context.Background(), env, ft, self, true); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(self); string(b) != "stale" || !strings.Contains(out.String(), "The hub publishes another gitsi; this machine has ") {
		t.Fatal("-check must change nothing")
	}
}

func TestApplyRejectsHashMismatch(t *testing.T) {
	env, _, self, ft := setup(t, "stale", "fresh")
	ft.content = "tampered"
	if err := apply(context.Background(), env, ft, self, false); err == nil || !strings.Contains(err.Error(), "does not match") {
		t.Fatalf("it should reject: %v", err)
	}
	if b, _ := os.ReadFile(self); string(b) != "stale" {
		t.Fatal("it was replaced with an unverified binary")
	}
}

func TestApplyNoPublishedBinary(t *testing.T) {
	env, _, self, ft := setup(t, "stale", "fresh")
	ft.hash = ""
	if err := apply(context.Background(), env, ft, self, false); err == nil || !strings.Contains(err.Error(), "publishes no gitsi") {
		t.Fatalf("it should fail: %v", err)
	}
	// a hash that is not SHA256 hex is refused before downloading (G01)
	ft.hash = strings.Repeat("zz", 32)
	if err := apply(context.Background(), env, ft, self, false); err == nil || ft.fetched != "" {
		t.Fatalf("%v, fetched %q", err, ft.fetched)
	}
}

func TestRunRoleRules(t *testing.T) {
	ctx := context.Background()
	env, _, _, _ := setup(t, "stale", "fresh")

	env.Config.Role = config.RoleHub
	if err := run(ctx, env, []string{"gitsi.exe"}); err == nil || !strings.Contains(err.Error(), "-publish") {
		t.Fatalf("on the hub, files without -publish must say how to publish: %v", err)
	}
	env.Config.Role = config.RoleEdge
	if err := run(ctx, env, []string{"-publish"}); err == nil || !strings.Contains(err.Error(), "only applies on the hub") {
		t.Fatalf("-publish on the edge must be rejected: %v", err)
	}
	if err := run(ctx, env, []string{"-missing"}); err == nil {
		t.Fatal("an unknown flag must fail")
	}
	env.Transport = noFetch{}
	if err := run(ctx, env, nil); err == nil || !strings.Contains(err.Error(), "download") {
		t.Fatalf("a transport without Fetch must be explained: %v", err)
	}
}

// noFetch is a Transport that cannot download files (it does not implement transport.Fetcher).
type noFetch struct{}

func (noFetch) Run(context.Context, string) (transport.Result, error)    { return transport.Result{}, nil }
func (noFetch) Stream(context.Context, string) (transport.Stream, error) { return nil, nil }
func (noFetch) Forward(context.Context, []transport.Forward) (transport.Tunnel, error) {
	return nil, nil
}

func TestPublishSelfInHub(t *testing.T) {
	home := t.TempDir()
	t.Setenv("USERPROFILE", home)
	t.Setenv("HOME", home)
	env, out, _, _ := setup(t, "x", "x")
	env.Config.Role = config.RoleHub
	if err := run(context.Background(), env, []string{"-publish"}); err != nil {
		t.Fatal(err)
	}
	self, _ := os.Executable()
	want, _ := install.FileSHA256(self)
	// where 1.x edges look, and this system's folder for 2.0 edges
	for _, pub := range []string{filepath.Join(home, ".gitsi", exeName(runtime.GOOS)), filepath.Join(home, ".gitsi", "bin", runtime.GOOS+"-"+runtime.GOARCH, exeName(runtime.GOOS))} {
		if got, err := install.FileSHA256(pub); err != nil || got != want {
			t.Fatalf("%s: %v\n%s", pub, err, out)
		}
	}
	if !strings.Contains(out.String(), want) {
		t.Fatalf("it must announce the hash: %s", out)
	}
}

type failFetch struct{ *fakeT }

func (failFetch) Fetch(context.Context, string, string) error { return os.ErrPermission }

func TestApplyFetchFailureLeavesNothingBehind(t *testing.T) {
	env, _, self, ft := setup(t, "stale", "fresh")
	err := apply(context.Background(), env, failFetch{ft}, self, false)
	if err == nil {
		t.Fatal("a download failure must be returned")
	}
	if b, _ := os.ReadFile(self); string(b) != "stale" {
		t.Fatal("the executable must not change")
	}
	if left, _ := filepath.Glob(self + ".new*"); len(left) != 0 {
		t.Fatal("the temporary file must not remain")
	}
}

// heldFetch signals when the download starts and finishes it only when released.
type heldFetch struct {
	*fakeT
	started, release chan struct{}
}

func (f heldFetch) Fetch(_ context.Context, _, local string) error {
	close(f.started)
	<-f.release
	return os.WriteFile(local, []byte(f.content), 0o755)
}

// Two updates at once (two consoles, or the tray and a console) would cross their renames: one moving the executable aside
// right after the other did. The second one stops at once and says why; the first one finishes.
func TestASecondUpdateWhileOneRunsStopsAndSaysWhy(t *testing.T) {
	env, _, self, ft := setup(t, "stale", "fresh")
	f := heldFetch{ft, make(chan struct{}), make(chan struct{})}
	first := make(chan error, 1)
	go func() { first <- apply(context.Background(), env, f, self, false) }()
	<-f.started
	e := *env
	e.Stdout, e.Stderr = &bytes.Buffer{}, &bytes.Buffer{}
	if err := apply(context.Background(), &e, ft, self, false); err == nil || !strings.Contains(err.Error(), "another gitsi update") {
		t.Fatalf("the second update must stop and say why: %v", err)
	}
	close(f.release)
	if err := <-first; err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(self); string(b) != "fresh" {
		t.Fatalf("the first update must finish: %q", b)
	}
	if left, _ := filepath.Glob(self + ".new*"); len(left) != 0 {
		t.Fatalf("temporary files remained: %v", left)
	}
}

// An interrupted update leaves its download behind; the next one removes it, but not a recent one that may be another update's.
func TestStaleDownloadsAreRemovedButRecentOnesKept(t *testing.T) {
	self := filepath.Join(t.TempDir(), "gitsi.exe")
	stale, recent := self+".new-1", self+".new-2"
	for _, p := range []string{stale, recent, self + ".new"} {
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	old := time.Now().Add(-2 * time.Hour)
	os.Chtimes(stale, old, old)
	os.Chtimes(self+".new", old, old) // the fixed name of 1.x
	removeStaleDownloads(self)
	if left, _ := filepath.Glob(self + ".new*"); len(left) != 1 || left[0] != recent {
		t.Fatalf("only the recent download must remain: %v", left)
	}
}

// A download with the right hash but for another system or processor leaves the current executable as it was.
func TestApplyRefusesABinaryThisMachineCannotRun(t *testing.T) {
	env, _, self, ft := setup(t, "stale", "not an executable")
	checkBinary = checkPlatform
	err := apply(context.Background(), env, ft, self, false)
	if err == nil || !strings.Contains(err.Error(), "cannot run") {
		t.Fatalf("%v", err)
	}
	if b, _ := os.ReadFile(self); string(b) != "stale" {
		t.Fatal("the executable must not change")
	}
	if left, _ := filepath.Glob(self + ".new*"); len(left) != 0 {
		t.Fatalf("the download must not remain: %v", left)
	}
}

// The hub runs the copy in the gitsi folder of a reserve, which must not stay behind the one that was updated.
func TestAReserveUpdatesTheGitsiTheHubRuns(t *testing.T) {
	for name, cur := range map[string]string{"updated": "stale", "already up to date": "fresh"} {
		t.Run(name, func(t *testing.T) {
			env, _, self, ft := setup(t, cur, "fresh")
			home := t.TempDir()
			t.Setenv("USERPROFILE", home)
			t.Setenv("HOME", home)
			env.Config.Role, env.Config.Reserve.Host = config.RoleEdge, "192.0.2.1"
			published := filepath.FromSlash(layout.ForHub(env.Config, home).Binary)
			if err := apply(t.Context(), env, ft, self, true); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(published); !os.IsNotExist(err) {
				t.Fatalf("-check must change nothing: %v", err)
			}
			if err := apply(t.Context(), env, ft, self, false); err != nil {
				t.Fatal(err)
			}
			if b, _ := os.ReadFile(published); string(b) != "fresh" {
				t.Errorf("the hub would run %q", b)
			}
		})
	}
}
