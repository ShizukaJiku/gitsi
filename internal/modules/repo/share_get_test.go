package repo

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/bridge"
	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/fault"
	"github.com/ShizukaJiku/gitsi/internal/hubop"
	"github.com/ShizukaJiku/gitsi/internal/layout"
	"github.com/ShizukaJiku/gitsi/internal/module"
	"github.com/ShizukaJiku/gitsi/internal/procx"
	"github.com/ShizukaJiku/gitsi/internal/transport"
	"github.com/ShizukaJiku/gitsi/internal/workdirs"
)

// fakeHub is a Transport that serves hub operations and refuses any PowerShell. The "real" hub is a temporary folder: git
// reaches it because insteadOf maps the hub's SSH alias to that path, so share and get run the real git.exe end to end.
type fakeHub struct {
	calls []string
	repos string // the hub's bridge, for the hub operations
	// call replaces the in-process hub of Call (a hub that fails or that does not keep to the contract)
	call func(stdout, stderr io.Writer) (int, error)
}

// Call serves a hub operation (docs/HUB-OPS.md) in process with this module's own operations, as `gitsi __hub` on a hub whose
// bridge is the rig's folder.
func (f *fakeHub) Call(ctx context.Context, cmd string, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	f.calls = append(f.calls, cmd)
	if f.call != nil {
		return f.call(stdout, stderr)
	}
	cfg := config.Default()
	cfg.Role, cfg.ReposDir = config.RoleHub, f.repos
	hub := &module.Env{Config: cfg, Stdout: stdout, Stderr: stderr}
	err := hubop.Serve(ctx, stdin, stdout, stderr, func(name string) (hubop.Handler, error) {
		for _, op := range (mod{}).HubOps() {
			if op.Name == name {
				return func(ctx context.Context, a json.RawMessage, emit func(hubop.Event)) (any, error) {
					return op.Run(ctx, hub, a, emit)
				}, nil
			}
		}
		return nil, &hubop.Error{Code: hubop.CodeUnknownOp, Message: name}
	})
	return 0, err
}

func (f *fakeHub) Run(_ context.Context, cmd string) (transport.Result, error) {
	f.calls = append(f.calls, cmd)
	return transport.Result{}, errors.New("the edge sends no PowerShell for repos: " + cmd)
}
func (*fakeHub) Stream(context.Context, string) (transport.Stream, error) {
	return nil, errors.New("not used")
}
func (*fakeHub) Forward(context.Context, []transport.Forward) (transport.Tunnel, error) {
	return nil, errors.New("not used")
}

type hubRig struct {
	t     *testing.T
	repos string // repos folder of the "hub" (with "/")
	hub   *fakeHub
	env   *module.Env
	out   *strings.Builder
}

func newHubRig(t *testing.T) *hubRig {
	t.Helper()
	gitEnv(t)
	tmp := t.TempDir()
	repos := filepath.ToSlash(filepath.Join(tmp, "hub", "repos"))
	if err := os.MkdirAll(repos, 0o755); err != nil {
		t.Fatal(err)
	}
	// The hub's alias (gitsi-hub:<repos>/x.git) becomes the local path.
	cfgFile := filepath.Join(tmp, "gitconfig")
	rule := "[url \"" + repos + "/\"]\n\tinsteadOf = gitsi-hub:" + repos + "/\n"
	if err := os.WriteFile(cfgFile, []byte(rule), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CONFIG_GLOBAL", cfgFile)

	r := &hubRig{t: t, repos: repos, out: &strings.Builder{}}
	r.hub = &fakeHub{}
	cfg := config.Default()
	cfg.Role = config.RoleEdge
	cfg.Hub.User = "user"
	r.env = &module.Env{
		Stdout: r.out, Stderr: r.out, Config: cfg, Transport: r.hub,
		Stdin:  strings.NewReader(""),
		HubOps: module.IndexHubOps(mod{}.HubOps()),
		LayoutFn: func(context.Context) (layout.Layout, error) {
			return layout.Layout{Repos: repos, Binary: "C:/hub/.gitsi/gitsi.exe"}, nil
		},
	}
	r.hub.repos = repos
	return r
}

// project creates a local repo with a commit on `branch`.
func project(t *testing.T, branch string) string {
	t.Helper()
	d := filepath.Join(t.TempDir(), "demo")
	if err := os.MkdirAll(d, 0o755); err != nil {
		t.Fatal(err)
	}
	gitCmd(t, d, "init", "-q", "-b", branch)
	if err := os.WriteFile(filepath.Join(d, "a.txt"), []byte("hola"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitCmd(t, d, "add", ".")
	gitCmd(t, d, "commit", "-qm", "init")
	return d
}

func TestShareThenGetRoundTrip(t *testing.T) {
	r := newHubRig(t)
	src := project(t, "trunk") // a branch that is not main: it must be respected
	t.Chdir(src)

	if err := share(context.Background(), r.env, []string{"-yes"}); err != nil {
		t.Fatalf("%v\n%s", err, r.out)
	}
	if !strings.Contains(r.out.String(), "Repo created on the hub") {
		t.Fatal(r.out.String())
	}
	if !recorded(t, "demo", src) {
		t.Fatal("the shared folder is recorded for the tray")
	}
	bare := r.repos + "/demo.git"
	if got := gitCmd(t, bare, "log", "--oneline", "trunk"); !strings.Contains(got, "init") {
		t.Fatalf("the hub did not receive the commit: %s", got)
	}
	// config instead of get-url: the latter applies insteadOf and would return the local path
	if url := gitCmd(t, src, "config", "--get", "remote.hub.url"); url != "gitsi-hub:"+bare {
		t.Fatalf("remote = %q", url)
	}
	// no -u: the branch does not track the hub
	if up, err := gitxOut(src, "rev-parse", "--abbrev-ref", "@{u}"); err == nil {
		t.Fatalf("share must not set an upstream: %s", up)
	}

	// sharing again reuses the repo and says what the hub holds
	r.out.Reset()
	if err := share(context.Background(), r.env, []string{"-yes"}); err != nil || !strings.Contains(r.out.String(), "already existed on the hub (branches: trunk)") {
		t.Fatalf("%v\n%s", err, r.out)
	}

	// get on the other machine
	dst := filepath.Join(t.TempDir(), "copy")
	r.out.Reset()
	if err := get(context.Background(), r.env, []string{"demo", "-dest", dst}); err != nil {
		t.Fatalf("%v\n%s", err, r.out)
	}
	if b, _ := os.ReadFile(filepath.Join(dst, "a.txt")); string(b) != "hola" {
		t.Fatal("get did not leave the checkout")
	}
	if gitCmd(t, dst, "branch", "--show-current") != "trunk" {
		t.Fatal("get must end up on the real branch")
	}
	if !recorded(t, "demo", dst) {
		t.Fatal("the folder get created is recorded for the tray")
	}
	if err := get(context.Background(), r.env, []string{"demo", "-dest", dst}); err == nil {
		t.Fatal("get on an existing target must fail")
	}
}

// A bridge repo that only holds origin mirrors still gets a checkout: from the default branch's mirror, or the only one.
func TestGetOfAMirrorOnlyRepoChecksOutAMirror(t *testing.T) {
	r := newHubRig(t)
	src := project(t, "trunk")
	for name, tc := range map[string]struct {
		mirrors []string
		branch  string
		says    string
	}{
		"default": {[]string{"main", "trunk"}, "main", "created 'main' from mirror/main"},
		"only":    {[]string{"release/1"}, "release/1", "created 'release/1' from mirror/release/1"},
		"unclear": {[]string{"a", "b"}, "", "only has origin mirrors: a, b"},
	} {
		bare := r.repos + "/" + name + ".git"
		gitCmd(t, src, "init", "-q", "--bare", "-b", "main", bare)
		for _, m := range tc.mirrors {
			gitCmd(t, src, "push", "-q", bare, "HEAD:refs/gitsi/mirror/"+m)
		}
		dst := filepath.Join(t.TempDir(), name)
		r.out.Reset()
		if err := get(t.Context(), r.env, []string{name, "-dest", dst}); err != nil || !strings.Contains(r.out.String(), tc.says) {
			t.Fatalf("%s: %v\n%s", name, err, r.out)
		}
		if !strings.Contains(gitCmd(t, dst, "config", "--get-all", "remote.hub.fetch"), mirrorRefspec) {
			t.Errorf("%s: a later fetch would not bring the mirrors", name)
		}
		if _, err := os.Stat(filepath.Join(dst, "a.txt")); (err == nil) != (tc.branch != "") {
			t.Errorf("%s: checkout: %v", name, err)
		}
		if tc.branch != "" && gitCmd(t, dst, "branch", "--show-current") != tc.branch {
			t.Errorf("%s: not on %s", name, tc.branch)
		}
	}
}

// recorded reports whether internal/workdirs holds that folder for that repo.
func recorded(t *testing.T, repo, dir string) bool {
	t.Helper()
	dirs, err := workdirs.List()
	if err != nil {
		t.Fatal(err)
	}
	want, _ := filepath.EvalSymlinks(dir)
	for _, d := range dirs {
		got, _ := filepath.EvalSymlinks(d.Path)
		if d.Repo == repo && strings.EqualFold(got, want) {
			return true
		}
	}
	return false
}

func gitxOut(dir string, args ...string) (string, error) {
	c := procx.Background(exec.Command("git", args...))
	c.Dir = dir
	b, err := c.Output()
	return strings.TrimSpace(string(b)), err
}

func TestShareCancelledAsksBeforeTouchingHub(t *testing.T) {
	r := newHubRig(t)
	t.Chdir(project(t, "main"))
	r.env.Stdin = strings.NewReader("n\n")
	if err := share(context.Background(), r.env, nil); err != nil {
		t.Fatal(err)
	}
	if len(r.hub.calls) != 0 || !strings.Contains(r.out.String(), "Cancelled") {
		t.Fatalf("without confirmation the hub must not be touched: %v\n%s", r.hub.calls, r.out)
	}
}

func TestShareNoPushAndHubFailure(t *testing.T) {
	r := newHubRig(t)
	src := project(t, "main")
	t.Chdir(src)
	if err := share(context.Background(), r.env, []string{"-yes", "-no-push"}); err != nil {
		t.Fatalf("%v\n%s", err, r.out)
	}
	if !strings.Contains(r.out.String(), "Push skipped") {
		t.Fatal(r.out.String())
	}
	if _, err := os.Stat(filepath.Join(r.repos, "demo.git", "refs", "heads", "main")); err == nil {
		t.Fatal("-no-push must push nothing")
	}

	// the hub could not create the repo: its error reaches the user and nothing changes here
	r.hub.call = func(stdout, _ io.Writer) (int, error) {
		io.WriteString(stdout, `{"v":1,"ok":false,"error":{"code":"failed","message":"access denied"}}`)
		return 0, nil
	}
	if err := share(context.Background(), r.env, []string{"-yes", "-name", "other", "-remote", "other"}); err == nil || !strings.Contains(err.Error(), "access denied") {
		t.Fatalf("the hub's error must reach the user: %v", err)
	}
	// ssh could not run
	r.hub.call = func(io.Writer, io.Writer) (int, error) { return 0, errors.New("no network") }
	if err := share(context.Background(), r.env, []string{"-yes", "-name", "other", "-remote", "other"}); err == nil || !strings.Contains(err.Error(), "no network") {
		t.Fatalf("%v", err)
	}
	if _, err := gitxOut(src, "config", "--get", "remote.other.url"); err == nil {
		t.Fatal("a share the hub refused adds no remote")
	}
}

// A push that fails after the hub created the repo leaves effects on both machines: the error says which, and the same share
// run again finds the repo (it reports its branches) and finishes.
func TestSharePartialFailureSaysWhatWasLeftAndRetryGoesOn(t *testing.T) {
	r := newHubRig(t)
	src := project(t, "main")
	t.Chdir(src)
	// the push goes to a pushurl that does not exist; the hub's repo is created anyway
	gitCmd(t, src, "remote", "add", "hub", "gitsi-hub:"+r.repos+"/demo.git")
	gitCmd(t, src, "config", "remote.hub.pushurl", filepath.Join(t.TempDir(), "missing.git"))
	err := share(context.Background(), r.env, []string{"-yes"})
	bare := r.repos + "/demo.git"
	for _, want := range []string{"could not push to the hub", "on the hub, the repo " + bare + " was created", "here, the remote 'hub' points to it", "running the same share again goes on"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("missing %q in %v", want, err)
		}
	}
	if _, statErr := os.Stat(filepath.Join(bare, "HEAD")); statErr != nil {
		t.Fatal("the hub's repo stays: the retry reuses it")
	}

	gitCmd(t, src, "config", "--unset", "remote.hub.pushurl")
	r.out.Reset()
	if err := share(context.Background(), r.env, []string{"-yes"}); err != nil {
		t.Fatalf("%v\n%s", err, r.out)
	}
	if !strings.Contains(r.out.String(), "already existed on the hub, without branches") {
		t.Fatalf("the retry reports the repo the failed share left: %s", r.out)
	}
	if got := gitCmd(t, bare, "log", "--oneline", "main"); !strings.Contains(got, "init") {
		t.Fatalf("the retry pushes: %s", got)
	}
}

// The hub validates repo.ensure-bare itself: a bad name or branch creates nothing, and a repeated request creates nothing twice.
func TestEnsureBareOpValidatesAndIsIdempotent(t *testing.T) {
	r := newHubRig(t)
	ensure := func(a bridge.EnsureArgs) (bridge.EnsureResult, error) {
		var res bridge.EnsureResult
		return res, r.env.CallHub(context.Background(), bridge.EnsureOp, a, &res, nil)
	}
	for _, bad := range []bridge.EnsureArgs{{Name: "x';calc", Branch: "main"}, {Name: "..", Branch: "main"}, {Name: "", Branch: "main"}, {Name: "ok", Branch: "a..b"}, {Name: "ok", Branch: ""}} {
		var he *hubop.Error
		if _, err := ensure(bad); !errors.As(err, &he) || he.Code != hubop.CodeInvalid {
			t.Errorf("%+v: %v", bad, err)
		}
	}
	if entries, _ := os.ReadDir(r.repos); len(entries) != 0 {
		t.Fatalf("an invalid request creates nothing: %v", entries)
	}
	if res, err := ensure(bridge.EnsureArgs{Name: "app", Branch: "trunk"}); err != nil || !res.Created {
		t.Fatalf("%+v %v", res, err)
	}
	if head := gitCmd(t, r.repos+"/app.git", "symbolic-ref", "HEAD"); head != "refs/heads/trunk" {
		t.Fatalf("HEAD on the requested branch: %s", head)
	}
	if res, err := ensure(bridge.EnsureArgs{Name: "app", Branch: "other"}); err != nil || res.Created || len(res.Branches) != 0 {
		t.Fatalf("a repeated request creates nothing: %+v %v", res, err)
	}
	if head := gitCmd(t, r.repos+"/app.git", "symbolic-ref", "HEAD"); head != "refs/heads/trunk" {
		t.Fatalf("a repeated request leaves the repo as it was: %s", head)
	}
}

func TestShareRejectsUnsafeNameAndNonRepo(t *testing.T) {
	r := newHubRig(t)
	t.Chdir(project(t, "main"))
	if err := share(context.Background(), r.env, []string{"-yes", "-name", "x';calc"}); err == nil {
		t.Fatal("a dangerous name must be rejected")
	}
	t.Chdir(t.TempDir())
	t.Setenv("GIT_CEILING_DIRECTORIES", filepath.Dir(t.TempDir()))
	if err := share(context.Background(), r.env, []string{"-yes"}); err == nil {
		t.Fatal("outside a repo it must fail")
	}
}

func TestGetValidatesInput(t *testing.T) {
	r := newHubRig(t)
	if err := get(context.Background(), r.env, nil); err == nil {
		t.Fatal("without a name it must explain the usage")
	}
	if err := get(context.Background(), r.env, []string{"x';calc"}); err == nil {
		t.Fatal("dangerous name")
	}
	if err := get(context.Background(), r.env, []string{"missing", "-dest", filepath.Join(t.TempDir(), "d")}); err == nil {
		t.Fatal("a missing repo must fail")
	}
}

func TestListOutputAndErrors(t *testing.T) {
	r := newHubRig(t)
	if err := list(context.Background(), r.env, nil); err != nil || !strings.Contains(r.out.String(), "No repos") {
		t.Fatalf("%v\n%s", err, r.out)
	}
	for _, d := range []string{"uno.git", "dos.git", "not-a-repo"} {
		if err := os.MkdirAll(filepath.Join(r.repos, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	r.out.Reset()
	if err := list(context.Background(), r.env, nil); err != nil || r.out.String() != "dos\nuno\n" {
		t.Fatalf("%v\n%q", err, r.out)
	}
	if last := r.hub.calls[len(r.hub.calls)-1]; last != "& 'C:/hub/.gitsi/gitsi.exe' __hub" {
		t.Fatalf("the edge asks the hub's gitsi, never PowerShell: %s", last)
	}
	// a hub without __hub (1.x) is told apart from a failure: the advice is to publish the same gitsi
	r.hub.call = func(_, stderr io.Writer) (int, error) {
		io.WriteString(stderr, "unknown command: __hub\n")
		return 2, nil
	}
	if err := list(context.Background(), r.env, nil); err == nil || !strings.Contains(fault.Format(mustFault(t, err)), "update -publish") {
		t.Fatalf("%v", err)
	}
	r.hub.call = func(io.Writer, io.Writer) (int, error) { return 0, errors.New("no network") }
	if err := list(context.Background(), r.env, nil); err == nil || err.Error() != "no network" {
		t.Fatalf("an ssh failure must be returned: %v", err)
	}
}

func mustFault(t *testing.T, err error) *fault.Error {
	t.Helper()
	fe, ok := fault.As(err)
	if !ok {
		t.Fatalf("not a fault: %v", err)
	}
	return fe
}

// Two unrelated folders with the same name never end up in the same bridge repo: share stops before setting the remote and
// pushing, says what the hub holds and how to share under another name (#46). A clone of the same project goes on.
func TestShareRefusesABridgeRepoOfAnotherProject(t *testing.T) {
	r := newHubRig(t)
	src := project(t, "main")
	t.Chdir(src)
	if err := share(context.Background(), r.env, []string{"-yes"}); err != nil {
		t.Fatalf("%v\n%s", err, r.out)
	}
	bare := r.repos + "/demo.git"
	before := gitCmd(t, bare, "for-each-ref")

	other := filepath.Join(t.TempDir(), "demo")
	gitCmd(t, filepath.Dir(other), "init", "-q", "-b", "develop", other)
	if err := os.WriteFile(filepath.Join(other, "b.txt"), []byte("another project"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitCmd(t, other, "add", ".")
	gitCmd(t, other, "commit", "-qm", "another project")
	t.Chdir(other)
	r.out.Reset()
	err := share(context.Background(), r.env, []string{"-yes"})
	if err == nil || !strings.Contains(err.Error(), "-name") || !strings.Contains(err.Error(), "main") {
		t.Fatalf("%v\n%s", err, r.out)
	}
	if after := gitCmd(t, bare, "for-each-ref"); after != before {
		t.Fatalf("the other project's bridge repo changed:\n%s\n%s", before, after)
	}
	if _, err := gitxOut(other, "config", "--get", "remote.hub.url"); err == nil {
		t.Fatal("the remote must not be set")
	}

	clone := filepath.Join(t.TempDir(), "demo")
	gitCmd(t, filepath.Dir(clone), "clone", "-q", src, clone)
	t.Chdir(clone)
	if err := share(context.Background(), r.env, []string{"-yes"}); err != nil {
		t.Fatalf("a clone of the same project shares into the same repo: %v\n%s", err, r.out)
	}
}

// share and get set the same remote, whether the hub announces its folder with a final slash or not.
func TestShareAndGetAgreeOnTheRemote(t *testing.T) {
	for _, slash := range []string{"", "/"} {
		r := newHubRig(t)
		r.env.LayoutFn = func(context.Context) (layout.Layout, error) {
			return layout.Layout{Repos: r.repos + slash, Binary: "C:/hub/.gitsi/gitsi.exe"}, nil
		}
		src, dst := project(t, "main"), filepath.Join(t.TempDir(), "copy")
		t.Chdir(src)
		if err := share(context.Background(), r.env, []string{"-yes"}); err != nil {
			t.Fatalf("%v\n%s", err, r.out)
		}
		if err := get(context.Background(), r.env, []string{"demo", "-dest", dst}); err != nil {
			t.Fatalf("%v\n%s", err, r.out)
		}
		want := "gitsi-hub:" + r.repos + "/demo.git"
		for _, dir := range []string{src, dst} {
			if got := gitCmd(t, dir, "config", "--get", "remote.hub.url"); got != want {
				t.Errorf("slash %q, %s: %q, want %q", slash, dir, got, want)
			}
		}
	}
}
