package mirrorcmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/bridge"
	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/desktop"
	"github.com/ShizukaJiku/gitsi/internal/gitx"
	"github.com/ShizukaJiku/gitsi/internal/hubop"
	"github.com/ShizukaJiku/gitsi/internal/layout"
	"github.com/ShizukaJiku/gitsi/internal/module"
	"github.com/ShizukaJiku/gitsi/internal/procx"
	"github.com/ShizukaJiku/gitsi/internal/transport"
)

func run(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := procx.Background(exec.Command("git", args...))
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// fakeHub serves the one hub operation mirror uses, repo.ensure-bare, against a local folder: on a real hub the repo module
// serves it, and mirror cannot import that module. The edge sends no PowerShell.
type fakeHub struct {
	t     *testing.T
	repos string
}

func (f fakeHub) Call(ctx context.Context, _ string, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	return 0, hubop.Serve(ctx, stdin, stdout, stderr, func(op string) (hubop.Handler, error) {
		if op != bridge.EnsureOp {
			return nil, &hubop.Error{Code: hubop.CodeUnknownOp, Message: op}
		}
		return func(_ context.Context, raw json.RawMessage, _ func(hubop.Event)) (any, error) {
			var a bridge.EnsureArgs
			if err := hubop.Args(raw, &a); err != nil {
				return nil, err
			}
			bare := filepath.Join(f.repos, a.Name+".git")
			if _, err := os.Stat(filepath.Join(bare, "HEAD")); err == nil {
				return bridge.EnsureResult{}, nil
			}
			run(f.t, "", "init", "-q", "--bare", "-b", a.Branch, bare)
			return bridge.EnsureResult{Created: true}, nil
		}, nil
	})
}

func (fakeHub) Run(_ context.Context, cmd string) (transport.Result, error) {
	return transport.Result{}, errors.New("unexpected command: " + cmd)
}
func (fakeHub) Stream(context.Context, string) (transport.Stream, error) {
	return nil, errors.New("not used")
}
func (fakeHub) Forward(context.Context, []transport.Forward) (transport.Tunnel, error) {
	return nil, errors.New("not used")
}

// rig: a profile of its own, a "hub" whose repos folder is local (git reaches it through insteadOf of the hub's alias), and
// origins at https://origin.test/<name>.git that insteadOf turns into local bare repos.
type rig struct {
	t       *testing.T
	tmp     string
	repos   string
	env     *module.Env
	out     *strings.Builder
	layouts int        // times the hub was asked for its layout
	gitArgs [][]string // every git command the module ran
	mu      sync.Mutex // several repos are synchronized at a time
}

func newRig(t *testing.T) *rig {
	t.Helper()
	tmp := t.TempDir()
	t.Setenv("USERPROFILE", filepath.Join(tmp, "profile"))
	t.Setenv("HOME", filepath.Join(tmp, "profile"))
	for k, v := range map[string]string{"GIT_AUTHOR_NAME": "t", "GIT_AUTHOR_EMAIL": "t@t", "GIT_COMMITTER_NAME": "t", "GIT_COMMITTER_EMAIL": "t@t"} {
		t.Setenv(k, v)
	}
	repos := filepath.ToSlash(filepath.Join(tmp, "hub", "repos"))
	origins := filepath.ToSlash(filepath.Join(tmp, "origins"))
	for _, d := range []string{repos, origins} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	gc := filepath.Join(tmp, "gitconfig")
	rules := "[url \"" + repos + "/\"]\n\tinsteadOf = gitsi-hub:" + repos + "/\n[url \"" + origins + "/\"]\n\tinsteadOf = https://origin.test/\n"
	if err := os.WriteFile(gc, []byte(rules), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CONFIG_GLOBAL", gc)

	r := &rig{t: t, tmp: tmp, repos: repos, out: &strings.Builder{}}
	prevGit, prevOrigin := newGit, originConfig
	newGit = func(dir string) *gitx.Git {
		g := prevGit(dir)
		inner := g.Run
		g.Run = func(ctx context.Context, d string, args ...string) (string, string, error) {
			r.mu.Lock()
			r.gitArgs = append(r.gitArgs, args)
			r.mu.Unlock()
			return inner(ctx, d, args...)
		}
		return g
	}
	originConfig = append(slices.Clone(prevOrigin), "-c", "protocol.file.allow=always") // the test's origins are folders
	t.Cleanup(func() { newGit, originConfig = prevGit, prevOrigin })

	cfg := config.Default()
	cfg.Hub.Host, cfg.Hub.User = "192.0.2.1", "user"
	persist(t, cfg)
	r.env = &module.Env{
		Stdin: strings.NewReader(""), Stdout: r.out, Stderr: r.out, Config: cfg, Transport: fakeHub{t, repos},
		HubOps: module.IndexHubOps([]module.HubOp{{Name: bridge.EnsureOp}}),
		LayoutFn: func(context.Context) (layout.Layout, error) {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.layouts++
			return layout.Layout{Repos: repos, Binary: "C:/hub/.gitsi/gitsi.exe"}, nil
		},
	}
	return r
}

// origin creates https://origin.test/<name>.git with a commit on each branch, and returns a working clone to add commits.
func (r *rig) origin(name string, branches ...string) string {
	r.t.Helper()
	bare := filepath.Join(r.tmp, "origins", name+".git")
	run(r.t, "", "init", "-q", "--bare", "-b", branches[0], bare)
	work := filepath.Join(r.tmp, "work-"+name)
	run(r.t, "", "clone", "-q", bare, work)
	for _, b := range branches {
		run(r.t, work, "checkout", "-q", "-B", b)
		r.commit(work, b+" init")
		run(r.t, work, "push", "-q", "origin", b)
	}
	return work
}

func (r *rig) commit(work, msg string) string {
	r.t.Helper()
	if err := os.WriteFile(filepath.Join(work, "f.txt"), []byte(msg+time.Now().String()), 0o644); err != nil {
		r.t.Fatal(err)
	}
	run(r.t, work, "add", ".")
	run(r.t, work, "commit", "-qm", msg)
	return run(r.t, work, "rev-parse", "HEAD")
}

func (r *rig) bridgeRef(name, ref string) string {
	cmd := procx.Background(exec.Command("git", "rev-parse", "--verify", "--quiet", ref))
	cmd.Dir = filepath.Join(r.repos, name+".git")
	out, _ := cmd.Output()
	return strings.TrimSpace(string(out))
}

func (r *rig) do(f func(context.Context, *module.Env, []string) error, args ...string) error {
	r.out.Reset()
	r.gitArgs = nil
	return f(context.Background(), r.env, args)
}

func (r *rig) pushes() int {
	n := 0
	for _, a := range r.gitArgs {
		if slices.Contains(a, "push") {
			n++
		}
	}
	return n
}

func TestDevstackSyncCarriesSeveralRepositories(t *testing.T) {
	r := newRig(t)
	var want []config.MirrorRepo
	tips := map[string]string{}
	for i := range 6 {
		name := fmt.Sprintf("app%d", i)
		tips[name] = run(t, r.origin(name, "development"), "rev-parse", "development")
		want = append(want, config.MirrorRepo{Name: name, URL: "https://origin.test/" + name + ".git", Branches: []string{"development"}})
	}
	got, err := SyncSelection(t.Context(), r.env, want)
	if err != nil || !maps.Equal(got, tips) {
		t.Fatalf("%v %v %s", got, err, r.out)
	}
	for name, tip := range tips {
		if r.bridgeRef(name, "refs/gitsi/mirror/development") != tip || !strings.Contains(r.out.String(), name+" ") {
			t.Errorf("%s did not reach the hub: %s", name, r.out)
		}
	}
	if !strings.Contains(r.out.String(), "6 repo(s) synchronized in") {
		t.Error(r.out)
	}
	if !strings.Contains(r.out.String(), "Mirrors") {
		t.Error(r.out)
	}
}

// The whole cycle: add, sync, ls. The mirror lands in the hidden ref; the bridge's branches (here, a development branch pushed by
// an old script) stay as they were.
func TestDevstackSyncSelectsOnlyRequestedRefs(t *testing.T) {
	r := newRig(t)
	work := r.origin("app", "development", "unrelated")
	bare := filepath.Join(r.repos, "app.git")
	run(t, "", "init", "-q", "--bare", "-b", "development", bare)
	unrelated := []string{"unrelated:refs/heads/unrelated", "unrelated:refs/gitsi/mirror/unrelated"}
	run(t, work, "push", "-q", bare, unrelated[0], unrelated[1])
	want := []config.MirrorRepo{{Name: "app", URL: "https://origin.test/app.git", Branches: []string{"development"}}}
	tip := run(t, work, "rev-parse", "development")
	assertSync := func() {
		t.Helper()
		r.gitArgs = nil
		got, err := SyncSelection(t.Context(), r.env, want)
		if err != nil || got["app"] != tip {
			t.Fatalf("sync confirmed %v, %v, want %s", got, err, tip)
		}
		for _, args := range r.gitArgs {
			for _, arg := range args {
				if strings.Contains(arg, "unrelated") || strings.Contains(arg, "refs/heads/*") || strings.Contains(arg, "refs/gitsi/mirror/*") {
					t.Fatalf("sync queried or fetched an unselected branch: %v", args)
				}
			}
		}
	}
	assertSync()
	r.out.Reset()
	assertSync()
	if !strings.Contains(r.out.String(), "1 repo(s) verified, 0 repo(s) synchronized") {
		t.Fatal(r.out.String())
	}
	for _, args := range r.gitArgs {
		if slices.Contains(args, "fetch") || slices.Contains(args, "push") {
			t.Fatalf("an unchanged selection transferred objects: %v", args)
		}
	}
	run(t, work, "push", "-q", "-f", bare, "unrelated:refs/gitsi/mirror/development")
	assertSync()
	if got := r.bridgeRef("app", "refs/gitsi/mirror/development"); got != tip {
		t.Fatalf("bridge has %s, want %s", got, tip)
	}
}

func TestAddSyncAndLs(t *testing.T) {
	r := newRig(t)
	work := r.origin("app", "development")
	old := filepath.Join(r.repos, "app.git")
	run(t, "", "init", "-q", "--bare", "-b", "development", old)
	run(t, work, "push", "-q", old, "development:development")
	oldTip := r.bridgeRef("app", "refs/heads/development")
	tip := r.commit(work, "new")
	run(t, work, "push", "-q", "origin", "development")

	if err := r.do(add, "app", "https://origin.test/app.git", "-branch", "development"); err != nil {
		t.Fatalf("%v\n%s", err, r.out)
	}
	if !strings.Contains(r.out.String(), "reused") {
		t.Errorf("the bridge repo existed: %s", r.out)
	}
	if err := r.do(syncCmd); err != nil {
		t.Fatalf("%v\n%s", err, r.out)
	}
	if got := r.bridgeRef("app", "refs/gitsi/mirror/development"); got != tip {
		t.Fatalf("mirror ref %q, want %q", got, tip)
	}
	if got := r.bridgeRef("app", "refs/heads/development"); got != oldTip {
		t.Fatalf("the bridge's own branch changed: %q", got)
	}
	if !strings.Contains(r.out.String(), "updated development") {
		t.Errorf("output: %s", r.out)
	}

	r.env.JSON = true
	if err := r.do(ls); err != nil {
		t.Fatal(err)
	}
	var rows []lsRow
	if err := json.Unmarshal([]byte(r.out.String()), &rows); err != nil || len(rows) != 1 || rows[0].Tip != tip || rows[0].CheckedAt.IsZero() || rows[0].ChangedAt.IsZero() {
		t.Fatalf("%v %s", err, r.out)
	}
}

// The first fetch from the origin brings only what the bridge lacks: the local copy is seeded from the bridge.
func TestAddSeedsFromBridge(t *testing.T) {
	r := newRig(t)
	work := r.origin("big", "main")
	for i := range 30 {
		r.commit(work, "c"+strconv.Itoa(i))
	}
	run(t, work, "push", "-q", "origin", "main")
	bare := filepath.Join(r.repos, "big.git")
	run(t, "", "init", "-q", "--bare", "-b", "main", bare)
	run(t, work, "push", "-q", bare, "main") // the bridge already has the history (e.g. shared before)
	r.commit(work, "one more")
	run(t, work, "push", "-q", "origin", "main")

	if err := r.do(add, "big", "https://origin.test/big.git", "-branch", "main"); err != nil {
		t.Fatalf("%v\n%s", err, r.out)
	}
	dir, _ := localDir("big")
	before := looseObjects(t, dir)
	if err := r.do(syncCmd); err != nil {
		t.Fatalf("%v\n%s", err, r.out)
	}
	if got := looseObjects(t, dir) - before; got > 5 {
		t.Fatalf("the origin sent %d objects: the seed was not used", got)
	}
	if out := run(t, dir, "for-each-ref", "refs/seed/"); out != "" {
		t.Fatalf("the seed refs stay after the first fetch: %s", out)
	}
}

func looseObjects(t *testing.T, dir string) int {
	t.Helper()
	for _, l := range strings.Split(run(t, dir, "count-objects", "-v"), "\n") {
		if v, ok := strings.CutPrefix(l, "count: "); ok {
			n, _ := strconv.Atoi(v)
			return n
		}
	}
	t.Fatal("no count")
	return 0
}

// A cycle asks several origins at once: one after another, it would keep the lock from devstack for minutes.
func TestSyncAsksSeveralOriginsAtATime(t *testing.T) {
	r := newRig(t)
	for _, name := range []string{"one", "two"} {
		r.origin(name, "main")
		if err := r.do(add, name, "https://origin.test/"+name+".git", "-branch", "main"); err != nil {
			t.Fatal(err)
		}
	}
	var together sync.WaitGroup // each fetch waits for the other one to start
	together.Add(2)
	both := make(chan struct{})
	go func() { together.Wait(); close(both) }()
	inner := newGit
	newGit = func(dir string) *gitx.Git {
		g := inner(dir)
		run := g.Run
		g.Run = func(ctx context.Context, d string, args ...string) (string, string, error) {
			if slices.Contains(args, "fetch") {
				together.Done()
				select {
				case <-both:
				case <-time.After(10 * time.Second):
					t.Error("the repos are synchronized one after another")
				}
			}
			return run(ctx, d, args...)
		}
		return g
	}
	defer func() { newGit = inner }()
	if err := r.do(syncCmd); err != nil || !strings.Contains(r.out.String(), "2 updated, 0 failed") {
		t.Fatalf("%v\n%s", err, r.out)
	}
}

// A cycle with no news on the origin connects to neither the bridge nor the hub.
func TestSyncUnchangedDoesNotPushOrAskTheHub(t *testing.T) {
	r := newRig(t)
	r.origin("app", "main")
	if err := r.do(add, "app", "https://origin.test/app.git", "-branch", "main"); err != nil {
		t.Fatal(err)
	}
	if err := r.do(syncCmd); err != nil || r.pushes() != 1 {
		t.Fatalf("%v pushes=%d\n%s", err, r.pushes(), r.out)
	}
	r.layouts = 0
	if err := r.do(syncCmd); err != nil {
		t.Fatal(err)
	}
	if r.pushes() != 0 || r.layouts != 0 || !strings.Contains(r.out.String(), "up to date") {
		t.Fatalf("pushes=%d layouts=%d\n%s", r.pushes(), r.layouts, r.out)
	}
}

// The mirror is exact: when the origin rewrites the branch, the bridge follows. A branch with folders (release/1) keeps its name.
func TestSyncFollowsRewrites(t *testing.T) {
	r := newRig(t)
	work := r.origin("app", "main", "release/1")
	if err := r.do(add, "app", "https://origin.test/app.git", "-branch", "main", "-branch", "release/1"); err != nil {
		t.Fatal(err)
	}
	if err := r.do(syncCmd); err != nil {
		t.Fatalf("%v\n%s", err, r.out)
	}
	run(t, work, "checkout", "-q", "main")
	run(t, work, "commit", "-q", "--amend", "-m", "rewritten")
	rewritten := run(t, work, "rev-parse", "HEAD")
	run(t, work, "push", "-q", "-f", "origin", "main")
	if err := r.do(syncCmd); err != nil {
		t.Fatalf("%v\n%s", err, r.out)
	}
	if got := r.bridgeRef("app", "refs/gitsi/mirror/main"); got != rewritten {
		t.Fatalf("main: %q, want %q", got, rewritten)
	}
	if r.bridgeRef("app", "refs/gitsi/mirror/release/1") == "" {
		t.Fatal("release/1 is missing")
	}
}

// One repo that fails does not stop the others; the command fails at the end, after reporting all.
func TestOneFailureDoesNotStopOthers(t *testing.T) {
	r := newRig(t)
	r.origin("good", "main")
	r.origin("gone", "main")
	for _, n := range []string{"gone", "good"} {
		if err := r.do(add, n, "https://origin.test/"+n+".git", "-branch", "main"); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.RemoveAll(filepath.Join(r.tmp, "origins", "gone.git")); err != nil {
		t.Fatal(err)
	}
	err := r.do(syncCmd)
	if err == nil || !strings.Contains(err.Error(), "1 of 2") {
		t.Fatalf("%v", err)
	}
	if !strings.Contains(r.out.String(), "gone") || !strings.Contains(r.out.String(), "error:") || r.bridgeRef("good", "refs/gitsi/mirror/main") == "" {
		t.Fatalf("%s", r.out)
	}
	st := loadState()
	if st.get("gone", "main").Error == "" || st.get("good", "main").Error != "" {
		t.Fatalf("%+v", st)
	}
}

// The local record of the bridge fell behind (another edge, a lost state): the lease fails, the real tip is read, and the push
// goes through.
func TestLeaseRecovers(t *testing.T) {
	r := newRig(t)
	work := r.origin("app", "main")
	if err := r.do(add, "app", "https://origin.test/app.git", "-branch", "main"); err != nil {
		t.Fatal(err)
	}
	if err := r.do(syncCmd); err != nil {
		t.Fatal(err)
	}
	dir, _ := localDir("app")
	run(t, dir, "update-ref", "-d", "refs/gitsi/pushed/main") // this edge forgets what the bridge has
	tip := r.commit(work, "next")
	run(t, work, "push", "-q", "origin", "main")
	if err := r.do(syncCmd); err != nil {
		t.Fatalf("%v\n%s", err, r.out)
	}
	if got := r.bridgeRef("app", "refs/gitsi/mirror/main"); got != tip {
		t.Fatalf("%q, want %q", got, tip)
	}
}

// git toward the origin may only use https and ssh, also when the user's git configuration rewrites the URL into something else.
func TestOriginProtocolsAreLimited(t *testing.T) {
	r := newRig(t)
	r.origin("app", "main")
	if err := r.do(add, "app", "https://origin.test/app.git", "-branch", "main"); err != nil {
		t.Fatal(err)
	}
	originConfig = originConfig[:len(originConfig)-2] // the real setting: the test's insteadOf turns the origin into a folder
	err := r.do(syncCmd)
	if err == nil || !strings.Contains(r.out.String(), "not allowed") {
		t.Fatalf("%v\n%s", err, r.out)
	}
}

// An origin that asks for a password is an error, never a wait: neither a prompt nor a credential manager window.
func TestCredentialRequestFailsFast(t *testing.T) {
	r := newRig(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("WWW-Authenticate", `Basic realm="test"`)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer srv.Close()
	gc := os.Getenv("GIT_CONFIG_GLOBAL")
	b, _ := os.ReadFile(gc)
	extra := fmt.Sprintf("[url \"%s/\"]\n\tinsteadOf = https://secret.test/\n", srv.URL)
	if err := os.WriteFile(gc, append(b, extra...), 0o644); err != nil {
		t.Fatal(err)
	}
	originConfig = append(originConfig, "-c", "protocol.http.allow=always")
	r.env.Config.Mirror.Repos = []config.MirrorRepo{{Name: "priv", URL: "https://secret.test/priv.git", Branches: []string{"main"}}}
	dir, _ := localDir("priv")
	run(t, "", "init", "-q", "--bare", dir)
	perRepo = 30 * time.Second
	t.Cleanup(func() { perRepo = 2 * time.Minute })
	start := time.Now()
	err := r.do(syncCmd)
	if err == nil || time.Since(start) > 25*time.Second {
		t.Fatalf("%v after %s\n%s", err, time.Since(start), r.out)
	}
	if strings.Contains(r.out.String(), "no answer within") {
		t.Fatalf("it waited until the deadline: %s", r.out)
	}
}

// A list is checked whole before anything is touched.
func TestAddListValidatesEverythingFirst(t *testing.T) {
	r := newRig(t)
	f := filepath.Join(r.tmp, "repos.txt")
	list := "# devstack\napp https://origin.test/app.git development\n\nbad file:///C:/x main\n"
	if err := os.WriteFile(f, []byte(list), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := r.do(add, "-list", f, "-yes"); err == nil || !strings.Contains(err.Error(), "invalid origin URL") {
		t.Fatalf("%v", err)
	}
	if len(r.env.Config.Mirror.Repos) != 0 || r.layouts != 0 {
		t.Fatalf("something was added: %+v", r.env.Config.Mirror)
	}
	// a good list asks first; without an answer, nothing happens
	if err := os.WriteFile(f, []byte("app https://origin.test/app.git development\nlib https://origin.test/lib.git main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := r.do(add, "-list", f); err != nil || !strings.Contains(r.out.String(), "Cancelled") || len(r.env.Config.Mirror.Repos) != 0 {
		t.Fatalf("%v %s", err, r.out)
	}
	if err := r.do(add, "-list", f, "-yes"); err != nil || len(r.env.Config.Mirror.Repos) != 2 {
		t.Fatalf("%v %s", err, r.out)
	}
}

// Adding a branch to a followed repo merges; another origin for the same repo is refused.
func TestAddMerges(t *testing.T) {
	r := newRig(t)
	r.origin("app", "main", "dev")
	if err := r.do(add, "app", "https://origin.test/app.git", "-branch", "main"); err != nil {
		t.Fatal(err)
	}
	if err := r.do(add, "app", "https://origin.test/app.git", "-branch", "dev", "-branch", "main"); err != nil {
		t.Fatal(err)
	}
	if got := r.env.Config.Mirror.Repos[0].Branches; !slices.Equal(got, []string{"main", "dev"}) {
		t.Fatal(got)
	}
	if err := r.do(add, "app", "https://origin.test/other.git", "-branch", "main"); err == nil || !strings.Contains(err.Error(), "already follows") {
		t.Fatalf("%v", err)
	}
}

func TestRm(t *testing.T) {
	r := newRig(t)
	r.origin("app", "main", "dev")
	if err := r.do(add, "app", "https://origin.test/app.git", "-branch", "main", "-branch", "dev"); err != nil {
		t.Fatal(err)
	}
	if err := r.do(syncCmd); err != nil {
		t.Fatal(err)
	}
	if err := r.do(rm, "app", "-branch", "dev"); err != nil {
		t.Fatalf("%v\n%s", err, r.out)
	}
	if r.bridgeRef("app", "refs/gitsi/mirror/dev") != "" || r.bridgeRef("app", "refs/gitsi/mirror/main") == "" {
		t.Fatal("only dev must go")
	}
	if got := r.env.Config.Mirror.Repos[0].Branches; !slices.Equal(got, []string{"main"}) {
		t.Fatal(got)
	}
	if err := r.do(rm, "app"); err != nil {
		t.Fatalf("%v\n%s", err, r.out)
	}
	dir, _ := localDir("app")
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("the local copy stays: %v", err)
	}
	if _, err := os.Stat(filepath.Join(r.repos, "app.git", "HEAD")); err != nil || r.bridgeRef("app", "refs/gitsi/mirror/main") != "" || len(r.env.Config.Mirror.Repos) != 0 {
		t.Fatal("the mirror refs must go, the bridge repo stays")
	}
	if len(loadState()) != 0 {
		t.Fatalf("%+v", loadState())
	}
}

// rm decides from the configuration read under the mirror lock: a mirror add that ended after this process loaded its copy
// must not leave the configuration following a repo whose local copy rm already removed.
func TestRmDecidesFromTheConfigurationOnDisk(t *testing.T) {
	r := newRig(t)
	r.origin("app", "main", "dev")
	if err := r.do(add, "app", "https://origin.test/app.git", "-branch", "main", "-branch", "dev"); err != nil {
		t.Fatal(err)
	}
	r.env.Config.Mirror.Repos[0].Branches = []string{"main"} // the copy rm loaded before the add of dev ended
	if err := r.do(rm, "app"); err != nil {
		t.Fatalf("%v\n%s", err, r.out)
	}
	onDisk, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	dir, _ := localDir("app")
	_, statErr := os.Stat(dir)
	if len(onDisk.Mirror.Repos) != 0 || !os.IsNotExist(statErr) {
		t.Fatalf("configuration and local copy disagree: %+v, local copy: %v", onDisk.Mirror.Repos, statErr)
	}
}

func TestAcquireWaitsForTheHolderAndNamesItWhenItGivesUp(t *testing.T) {
	holder := filepath.Join(t.TempDir(), ".lock-holder")
	busy := 3
	told := 0
	release, err := acquire(t.Context(), func() (func(), error) {
		if busy--; busy > 0 {
			return nil, desktop.ErrRunning
		}
		return func() {}, nil
	}, holder, time.Second, time.Millisecond, func(string) { told++ })
	if err != nil {
		t.Fatalf("a lock that frees up within the wait must be taken: %v", err)
	}
	if told != 1 {
		t.Fatalf("the wait must be announced once, not %d times", told)
	}
	if raw, _ := os.ReadFile(holder); !strings.Contains(string(raw), "pid") {
		t.Fatalf("holder file = %q", raw)
	}
	release()
	if _, err := os.Stat(holder); err == nil {
		t.Fatal("releasing must remove the holder file")
	}
	if err := os.WriteFile(holder, []byte("gitsi watch (pid 42)"), 0o600); err != nil {
		t.Fatal(err)
	}
	busyLock := func() (func(), error) { return nil, desktop.ErrRunning }
	_, err = acquire(t.Context(), busyLock, holder, 5*time.Millisecond, time.Millisecond, nil)
	if err == nil || !strings.Contains(err.Error(), "gitsi watch (pid 42)") {
		t.Fatalf("the error must name the holder: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	if _, err = acquire(ctx, busyLock, holder, time.Minute, time.Minute, func(string) { cancel() }); !errors.Is(err, context.Canceled) {
		t.Fatalf("Ctrl+C must end the wait: %v", err)
	}
}

// opened counts the attempts to open a session with the hub, which only the report of a cycle does.
type opened struct {
	fakeHub
	n *atomic.Int64
}

func (o opened) Stream(ctx context.Context, cmd string) (transport.Stream, error) {
	o.n.Add(1)
	return o.fakeHub.Stream(ctx, cmd)
}

// signal tells seen, which has room for one, when a line with mark is written.
type signal struct {
	w    io.Writer
	mark string
	seen chan struct{}
}

func (s *signal) Write(p []byte) (int, error) {
	if strings.Contains(string(p), s.mark) {
		select {
		case s.seen <- struct{}{}:
		default:
		}
	}
	return s.w.Write(p)
}

// What reached the hub is in the state and reported, also when another repo fails; one merely interrupted by that failure is not
// recorded as failed.
func TestDevstackSyncSavesTheStateEvenWhenARepoFails(t *testing.T) {
	r := newRig(t)
	good, bad, cut := r.origin("good", "main"), r.origin("bad", "main"), r.origin("cut", "main")
	var want []config.MirrorRepo
	for _, name := range []string{"good", "bad", "cut"} {
		want = append(want, config.MirrorRepo{Name: name, URL: "https://origin.test/" + name + ".git", Branches: []string{"main"}})
	}
	sessions := &atomic.Int64{}
	r.env.Transport = opened{fakeHub{t, r.repos}, sessions}
	done := &signal{w: r.out, mark: "good ", seen: make(chan struct{}, 1)}
	r.env.Stderr = done
	if _, err := SyncSelection(t.Context(), r.env, want); err != nil {
		t.Fatal(err)
	}
	first := loadState()
	for name, work := range map[string]string{"good": good, "bad": bad, "cut": cut} {
		if s := first.get(name, "main"); s.Tip != run(t, work, "rev-parse", "HEAD") || s.CheckedAt.IsZero() || s.Error != "" {
			t.Errorf("%s after a full cycle: %+v", name, s)
		}
	}
	if sessions.Swap(0) == 0 {
		t.Error("the hub was not told about the full cycle")
	}
	<-done.seen

	tip := r.commit(good, "news")
	run(t, good, "push", "-q", "origin", "main")
	run(t, cut, "commit", "-q", "--allow-empty", "-m", "news")
	run(t, cut, "push", "-q", "origin", "main")
	if err := os.RemoveAll(filepath.Join(r.tmp, "origins", "bad.git")); err != nil {
		t.Fatal(err)
	}
	// bad fails only once good has finished and cut is in the middle of its fetch, which lasts until it is interrupted
	fetching := make(chan struct{})
	wait := sync.OnceFunc(func() {
		for _, c := range []chan struct{}{done.seen, fetching} {
			select {
			case <-c:
			case <-time.After(10 * time.Second):
				t.Error("the other repos did not get there")
			}
		}
	})
	inner := newGit
	newGit = func(dir string) *gitx.Git {
		g := inner(dir)
		git, name := g.Run, filepath.Base(dir)
		g.Run = func(ctx context.Context, d string, args ...string) (string, string, error) {
			if strings.HasPrefix(name, "cut") && slices.Contains(args, "fetch") {
				close(fetching)
				<-ctx.Done()
				return "", "", ctx.Err()
			}
			if strings.HasPrefix(name, "bad") {
				wait()
			}
			return git(ctx, d, args...)
		}
		return g
	}
	if _, err := SyncSelection(t.Context(), r.env, want); err == nil || !strings.Contains(err.Error(), "bad: ") {
		t.Fatalf("%v", err)
	}
	st := loadState()
	if s := st.get("good", "main"); s.Tip != tip || !s.CheckedAt.After(first.get("good", "main").CheckedAt) {
		t.Errorf("good reached the hub and the state does not know: %+v", s)
	}
	if s := st.get("bad", "main"); s.Error == "" {
		t.Errorf("the failure is not in the state: %+v", s)
	}
	if s := st.get("cut", "main"); s.Error != "" {
		t.Errorf("an interrupted repo did not fail: %+v", s)
	}
	if sessions.Load() == 0 {
		t.Error("the hub was not told about the cycle with a failure")
	}
}
