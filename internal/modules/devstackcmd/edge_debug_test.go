package devstackcmd

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/devstack"
	"github.com/ShizukaJiku/gitsi/internal/hubop"
	"github.com/ShizukaJiku/gitsi/internal/mailbox"
)

// edgeRepo makes a repository with two commits and returns its directory, the first commit and the git helper.
func edgeRepo(t *testing.T) (dir, first string, git func(args ...string) string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("requires Git")
	}
	dir = filepath.Join(t.TempDir(), "orders")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	git = func(args ...string) string {
		t.Helper()
		out, err := devstack.Exec(t.Context(), dir, nil, nil, append([]string{"git", "-c", "user.name=F", "-c", "user.email=f@example.invalid"}, args...)...)
		if err != nil {
			t.Fatalf("git %v: %v", args, err)
		}
		return strings.TrimSpace(string(out))
	}
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	git("init", "--quiet", "-b", "development")
	write(".gitignore", "build/\n")
	write("a.txt", "one\n")
	write("gone.txt", "bye\n")
	git("add", ".")
	git("commit", "-qm", "first")
	first = git("rev-parse", "HEAD")
	write("b.txt", "two\n")
	git("add", ".")
	git("commit", "-qm", "second")
	return dir, first, git
}

func TestWorkingPatchCoversEveryChangeAndLeavesTheIndexAlone(t *testing.T) {
	dir, first, git := edgeRepo(t)
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("a.txt", "one\nedited\n") // unstaged
	write("staged.txt", "staged\n") // staged
	git("add", "staged.txt")
	write("fresh.txt", "untracked\n") // untracked
	if err := os.Mkdir(filepath.Join(dir, "build"), 0o700); err != nil {
		t.Fatal(err)
	}
	write("build/out.class", "ignored")
	if err := os.Remove(filepath.Join(dir, "gone.txt")); err != nil {
		t.Fatal(err)
	}
	before := git("status", "--porcelain")

	patch, files, err := workingPatch(t.Context(), dir, first, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	text := string(patch)
	for _, want := range []string{"b/a.txt", "b/staged.txt", "b/fresh.txt", "b/b.txt", "a/gone.txt"} {
		if !strings.Contains(text, want) {
			t.Errorf("patch misses %s", want)
		}
	}
	if strings.Contains(text, "out.class") || files != 5 {
		t.Errorf("ignored files must stay out; files = %d", files)
	}
	if after := git("status", "--porcelain"); after != before {
		t.Fatalf("the repository's index changed:\n%s\n--\n%s", before, after)
	}
	if clean, _, err := workingPatch(t.Context(), t.TempDir(), first, io.Discard); err == nil && len(clean) != 0 {
		t.Fatal("a folder that is not a repository must not give a patch")
	}
}

func TestPatchBaseIsWhereTheHistoriesMeet(t *testing.T) {
	dir, first, git := edgeRepo(t)
	head := git("rev-parse", "HEAD")
	if got, err := patchBase(t.Context(), dir, debugResult{Branch: "development", Mirror: first}, nil); err != nil || got != first {
		t.Fatalf("mirror behind: %q %v", got, err)
	}
	if got, err := patchBase(t.Context(), dir, debugResult{Branch: "development", Mirror: head}, nil); err != nil || got != head {
		t.Fatalf("same commit: %q %v", got, err)
	}
	var sent []string
	ahead := func(base string) func([]string) (string, error) {
		return func(commits []string) (string, error) { sent = commits; return base, nil }
	}
	if got, err := patchBase(t.Context(), dir, debugResult{Branch: "development", Mirror: strings.Repeat("b", 40)}, ahead(first)); err != nil || got != first {
		t.Fatalf("a mirror ahead of this repository: the hub says where they meet: %q %v", got, err)
	}
	if len(sent) != 2 || sent[0] != head || sent[1] != first {
		t.Fatalf("the history goes from the newest: %v", sent)
	}
	if _, err := patchBase(t.Context(), dir, debugResult{Branch: "development", Mirror: strings.Repeat("b", 40)}, ahead("")); err == nil || !strings.Contains(err.Error(), "fetch origin") {
		t.Fatalf("a mirror commit this repository lacks: %v", err)
	}
}

func TestEdgeDebugAsksTheHubAndSendsTheBase(t *testing.T) {
	dir, first, git := edgeRepo(t)
	head := git("rev-parse", "HEAD")
	mirror := first
	t.Chdir(dir)
	var calls []debugArgs
	hub := &hubFake{ops: map[string]hubop.Handler{"devstack.develop": func(_ context.Context, raw json.RawMessage, _ func(hubop.Event)) (any, error) {
		var a debugArgs
		if err := json.Unmarshal(raw, &a); err != nil {
			return nil, err
		}
		calls = append(calls, a)
		if a.Project == "" {
			return debugResult{Candidates: []debugCandidate{{"shop", "orders-api", "local"}, {"demo", "orders-api", "local"}}}, nil
		}
		if a.Resolve {
			return debugResult{Project: a.Project, Service: a.Service, Environment: "local", Branch: "development", Mirror: mirror}, nil
		}
		return debugResult{Project: a.Project, Service: a.Service, Environment: "local", Port: 5005, Commit: a.Base}, nil
	}}}
	env, stdout, _ := edgeEnv(hub)
	env.Quiet = true

	err := edgeDevelop(t.Context(), env, "debug", developOptions{})
	if err == nil || !strings.Contains(err.Error(), "shop/orders-api") || !strings.Contains(err.Error(), "--project") {
		t.Fatalf("several matches without a terminal must list them: %v", err)
	}
	if !strings.Contains(strings.Join(calls[0].Repos, " "), "orders") || calls[0].Edge == "" {
		t.Fatalf("the edge must send the repository names and its identity: %+v", calls[0])
	}

	// the mirror lacks the commit "second": the patch must travel, and sending is opt-in
	calls = nil
	if err := edgeDevelop(t.Context(), env, "debug", developOptions{project: "shop", service: "orders-api"}); err == nil || !strings.Contains(err.Error(), `"send"`) {
		t.Fatalf("a patch needs the send feature: %v", err)
	}

	// the mirror is at HEAD and nothing is uncommitted: no patch, the hub builds the base
	mirror, calls = head, nil
	if err := edgeDevelop(t.Context(), env, "debug", developOptions{project: "shop", service: "orders-api", noTunnel: true}); err != nil {
		t.Fatal(err)
	}
	last := calls[len(calls)-1]
	if last.Resolve || last.Base != head || last.Patch != "" || last.Action != "debug" {
		t.Fatalf("last call: %+v", last)
	}
	if !strings.Contains(stdout.String(), "JVM debugger at 127.0.0.1:5005 on the hub") {
		t.Fatalf("output: %q", stdout.String())
	}
}

func TestEdgeDeploySaysWhereTheSourceComesFromAndOpensNothing(t *testing.T) {
	dir, _, git := edgeRepo(t)
	git("switch", "--quiet", "--create", "feat/local-only")
	head := git("rev-parse", "HEAD")
	t.Chdir(dir)
	var last debugArgs
	hub := &hubFake{ops: map[string]hubop.Handler{"devstack.develop": func(_ context.Context, raw json.RawMessage, _ func(hubop.Event)) (any, error) {
		last = debugArgs{}
		err := json.Unmarshal(raw, &last)
		return debugResult{Project: "shop", Service: "web", Environment: "local", Branch: "development", Mirror: head, Commit: head}, err
	}}}
	env, stdout, _ := edgeEnv(hub)
	env.Quiet = true
	if err := edgeDevelop(t.Context(), env, "deploy", developOptions{project: "shop", service: "web"}); err != nil {
		t.Fatal(err)
	}
	if last.Action != "deploy" || last.Head != head || last.Branch != "feat/local-only" || last.Base != head || last.validate() != nil {
		t.Fatalf("request: %+v (%v)", last, last.validate())
	}
	if out := stdout.String(); !strings.Contains(out, "feat/local-only@") || strings.Contains(out, "debugger") {
		t.Fatalf("output: %q", out)
	}
	old := &hubFake{ops: map[string]hubop.Handler{"devstack.develop": func(context.Context, json.RawMessage, func(hubop.Event)) (any, error) {
		return nil, invalidRequest("invalid devstack debug request")
	}}}
	env, _, _ = edgeEnv(old)
	if err := edgeDevelop(t.Context(), env, "deploy", developOptions{project: "shop", service: "web"}); err == nil || !strings.Contains(err.Error(), "gitsi update") {
		t.Fatalf("a hub that does not know deploy: %v", err)
	}
}

func TestEdgeUndoNeedsNoRepository(t *testing.T) {
	t.Chdir(t.TempDir()) // not a git repository
	var seen debugArgs
	hub := &hubFake{ops: map[string]hubop.Handler{"devstack.develop": func(_ context.Context, raw json.RawMessage, _ func(hubop.Event)) (any, error) {
		seen = debugArgs{} // a reply omits empty fields: do not inherit the earlier call
		err := json.Unmarshal(raw, &seen)
		return debugResult{Project: seen.Project, Service: seen.Service, Environment: "local", Commit: "abc"}, err
	}}}
	env, _, _ := edgeEnv(hub)
	env.Quiet = true
	if err := edgeDevelop(t.Context(), env, "undo", developOptions{project: "shop", service: "orders-api"}); err != nil {
		t.Fatal(err)
	}
	if seen.Action != "undo" || seen.Project != "shop" || len(seen.Repos) != 0 || seen.Resolve {
		t.Fatalf("request: %+v", seen)
	}
}

func TestEdgeDebugUploadsPatchAndReadsStateWhenDeploymentReplyIsLost(t *testing.T) {
	dir, first, _ := edgeRepo(t)
	t.Chdir(dir)
	store := &mailbox.Store{Root: t.TempDir()}
	selection := debugResult{Project: "shop", Service: "api", Environment: "dev", Branch: "main", Mirror: first}
	applyCalls := 0
	hub := &hubFake{ops: map[string]hubop.Handler{
		"devstack.develop": func(_ context.Context, raw json.RawMessage, _ func(hubop.Event)) (any, error) {
			var req debugArgs
			if err := json.Unmarshal(raw, &req); err != nil {
				return nil, err
			}
			if req.Resolve {
				return selection, nil
			}
			applyCalls++
			if req.Project != selection.Project || req.Service != selection.Service || req.Base != first || req.Patch == "" {
				t.Fatalf("invalid apply request %+v", req)
			}
			patch, err := readPatch(store, req.Patch)
			if err != nil || !strings.Contains(string(patch), "diff --git") {
				t.Fatalf("uploaded patch was not readable: %v", err)
			}
			return nil, errDropped
		},
		"devstack.status": func(_ context.Context, raw json.RawMessage, _ func(hubop.Event)) (any, error) {
			var req request
			if err := json.Unmarshal(raw, &req); err != nil {
				return nil, err
			}
			if req.Project != selection.Project || req.Environment != selection.Environment {
				t.Fatalf("invalid status request %+v", req)
			}
			return devstack.State{Stage: "debug build", InProgress: true}, nil
		},
	}}
	env, out, stderr := edgeEnv(hub)
	env.Config.Policy.AllowSend = true
	env.Config.Policy.Audit = false
	env.Transport = bundleTransport{hubFake: hub, store: store}
	err := edgeDevelop(t.Context(), env, "debug", developOptions{project: "shop", service: "api", noTunnel: true})
	if err == nil || !strings.Contains(err.Error(), "got no answer") || !strings.Contains(out.String(), "Stage: debug build") ||
		!strings.Contains(stderr.String(), "Sending") {
		t.Fatalf("result %v, stdout %q, stderr %q", err, out, stderr)
	}
	if applyCalls != 1 || !slices.Equal(hub.calls, []string{"devstack.develop", "devstack.develop", "devstack.status"}) {
		t.Fatalf("the edge repeated an uncertain deployment: applied %d times, calls %v", applyCalls, hub.calls)
	}
}

// The hub applies the patch with git apply: the user's own diff settings must not shape it.
func TestWorkingPatchIgnoresTheUsersDiffSettings(t *testing.T) {
	for name, config := range map[string][]string{
		"noprefix": {"diff.noprefix", "true"},
		"textconv": {"diff.upper.textconv", "git hash-object"},
		"relative": {"diff.relative", "true"},
	} {
		dir, first, git := edgeRepo(t)
		if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("one\nedited\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if name == "textconv" {
			if err := os.WriteFile(filepath.Join(dir, ".git", "info", "attributes"), []byte("a.txt diff=upper\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		git("config", config[0], config[1])
		patch, _, err := workingPatch(t.Context(), dir, first, io.Discard)
		if err != nil {
			t.Fatal(name, err)
		}
		file := filepath.Join(t.TempDir(), "p")
		if err := os.WriteFile(file, patch, 0o600); err != nil {
			t.Fatal(err)
		}
		// the hub's copy: the base commit, without the edge's settings
		hub := filepath.Join(t.TempDir(), "hub")
		git("clone", "-q", "--no-checkout", dir, hub)
		git("-C", hub, "checkout", "-q", first)
		git("-C", hub, "apply", "--binary", file)
		if got, err := os.ReadFile(filepath.Join(hub, "a.txt")); err != nil || !strings.Contains(string(got), "edited") {
			t.Fatal(name, string(got), err)
		}
	}
}

// A clone left inside the working copy is not part of the changes the hub receives.
func TestWorkingPatchLeavesOutANestedClone(t *testing.T) {
	dir, first, git := edgeRepo(t)
	git("clone", "-q", dir, "tools")
	patch, files, err := workingPatch(t.Context(), dir, first, io.Discard)
	if err != nil || strings.Contains(string(patch), "tools") || files != 1 {
		t.Fatalf("%d %v\n%s", files, err, patch)
	}
}
