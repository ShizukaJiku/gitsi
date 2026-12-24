package devstackcmd

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/devstack"
	"github.com/ShizukaJiku/gitsi/internal/hubclient"
	"github.com/ShizukaJiku/gitsi/internal/hubop"
	"github.com/ShizukaJiku/gitsi/internal/mailbox"
	"github.com/ShizukaJiku/gitsi/internal/module"
	"github.com/ShizukaJiku/gitsi/internal/policy"
	"github.com/ShizukaJiku/gitsi/internal/progress"
	"github.com/ShizukaJiku/gitsi/internal/transport"
)

type developOptions struct {
	project, service   string
	port               int
	via                string
	noProxy            bool
	noTunnel           bool
	idea, explicitIdea bool
}

// edgeDevelop is debug, deploy, undo and follow started from an edge: the hub builds and deploys; the edge only says which repository
// it is in and, for debug and deploy, sends its uncommitted changes as a patch relative to a commit the hub's mirror has.
func edgeDevelop(ctx context.Context, env *module.Env, action string, o developOptions) error {
	req := debugArgs{Action: action, Project: o.project, Service: o.service, Edge: localEdge(), Port: o.port, Via: o.via, NoProxy: o.noProxy, Resolve: true}
	dir := ""
	if buildsSource(action) || o.project == "" || o.service == "" {
		var names map[string]bool
		var err error
		if dir, names, err = repoContext(ctx); err != nil {
			return err
		}
		for name := range names {
			if repoName.MatchString(name) {
				req.Repos = append(req.Repos, name)
			}
		}
		slices.Sort(req.Repos)
	}
	bound, cancel := context.WithTimeout(ctx, 2*time.Hour)
	defer cancel()
	var found debugResult
	if err := env.CallHub(bound, "devstack.develop", req, &found, nil); err != nil {
		if refused := (*hubop.Error)(nil); action == "deploy" && errors.As(err, &refused) && refused.Code == hubop.CodeInvalid {
			return fmt.Errorf("the hub's gitsi may be older than devstack deploy: update it with gitsi update on the hub: %w", err)
		}
		return err
	}
	if len(found.Candidates) > 0 {
		labels := make([]string, len(found.Candidates))
		for i, c := range found.Candidates {
			labels[i] = fmt.Sprintf("%s/%s (%s)", c.Project, c.Service, c.Environment)
		}
		i, err := chooseOne(env, labels)
		if err != nil {
			return err
		}
		req.Project, req.Service = found.Candidates[i].Project, found.Candidates[i].Service
		found = debugResult{}
		if err := env.CallHub(bound, "devstack.develop", req, &found, nil); err != nil {
			return err
		}
	}
	req.Project, req.Service, req.Resolve = found.Project, found.Service, false
	var err error
	if buildsSource(action) {
		if req.Head, req.Branch, err = localSource(bound, dir); err != nil {
			return err
		}
		base, err := patchBase(bound, dir, found, func(commits []string) (string, error) {
			ask, answer := req, debugResult{}
			ask.Resolve, ask.Commits = true, commits
			err := env.CallHub(bound, "devstack.develop", ask, &answer, nil)
			return answer.Base, err
		})
		if err != nil {
			return err
		}
		req.Base = base
		patch, files, err := workingPatch(bound, dir, base, env.Stderr)
		if err != nil {
			return err
		}
		switch {
		case len(patch) == 0:
			fmt.Fprintf(env.Stderr, "No changes to send: the hub builds %s from its mirror.\n", progress.ShortCommit(base))
		case len(patch) > devstack.MaxPatch:
			return fmt.Errorf("the changes are %s; the limit is %s: commit or ignore generated files", progress.Bytes(int64(len(patch))), progress.Bytes(devstack.MaxPatch))
		default:
			if err := policy.Check(env.Config.Policy, policy.Send); err != nil {
				return err
			}
			fmt.Fprintf(env.Stderr, "Sending %d changed files (%s) to the hub.\n", files, progress.Bytes(int64(len(patch))))
			if req.Patch, err = sendPatch(bound, env, patch, found.Project); err != nil {
				return err
			}
		}
	}
	label := map[string]string{"debug": "Building your source on the hub", "deploy": "Building your source on the hub", "undo": "Restoring the previous deployment on the hub", "follow": "Returning the service to the mirror on the hub"}[action]
	report, stop := env.Progress().Track(label)
	defer stop()
	var done debugResult
	err = env.CallHub(bound, "devstack.develop", req, &done, func(e hubop.Event) {
		if e.Type == "progress" {
			report(e.Message)
		}
	})
	stop()
	if err != nil {
		return unansweredDevelop(ctx, env, action, found, err)
	}
	if env.JSON {
		return env.PrintJSON(done)
	}
	fmt.Fprintf(env.Stdout, "%s/%s (%s) @ %s\n", done.Project, done.Service, done.Environment, progress.ShortCommit(done.Commit))
	if action == "deploy" {
		fmt.Fprintf(env.Stdout, "Deployed from %s. It stays until gitsi devstack undo (the previous deployment) or follow (the mirror).\n",
			sourceLabel(devstack.EdgeSource{Edge: req.Edge, Branch: req.Branch, Commit: req.Head}))
	}
	if done.Port == 0 || action != "debug" {
		return nil
	}
	if o.noTunnel {
		fmt.Fprintf(env.Stdout, "JVM debugger at 127.0.0.1:%d on the hub (no tunnel: open one with gitsi svc up or ssh -L)\n", done.Port)
		return nil
	}
	local, err := freeLoopbackPort(done.Port)
	if err != nil {
		return err
	}
	if file := ideaConfig(env, dir, done.Project, done.Service, local, o.idea, o.explicitIdea); file != "" {
		fmt.Fprintln(env.Stdout, "IntelliJ Remote JVM Debug:", file)
	}
	_ = policy.Audit(env.Config.Policy, "devstack.tunnel", fmt.Sprintf("%s/%s 127.0.0.1:%d -> hub:%d", done.Project, done.Service, local, done.Port))
	fmt.Fprintf(env.Stdout, "JVM debugger at 127.0.0.1:%d (tunnel to the hub, on this machine only). Ctrl+C closes the tunnel; the service stays deployed.\n", local)
	ctx, stopSignals := signal.NotifyContext(ctx, os.Interrupt)
	defer stopSignals()
	if err := transport.Hold(ctx, env.Transport, []transport.Forward{{LocalPort: local, RemotePort: done.Port}}, func() error { return policy.Live(policy.Exec) },
		func(format string, a ...any) { fmt.Fprintf(env.Stderr, format+"\n", a...) }, transport.Sleep); err != nil {
		return fmt.Errorf("could not open the tunnel to the debugger (did the hub refuse forwarding?): %w", err)
	}
	return nil
}

// localSource is the commit and branch this working copy is on; without a branch (a detached HEAD) that is empty.
func localSource(ctx context.Context, dir string) (head, branch string, err error) {
	out, err := devstack.Exec(ctx, dir, nil, nil, "git", "rev-parse", "--verify", "HEAD")
	if err != nil {
		return "", "", fmt.Errorf("read the working copy: %w", err)
	}
	if name, err := devstack.Exec(ctx, dir, nil, nil, "git", "symbolic-ref", "--quiet", "--short", "HEAD"); err == nil {
		branch = strings.TrimSpace(string(name))
	}
	return strings.TrimSpace(string(out)), branch, nil
}

// sourceLabel writes an edge's source: branch@commit of user@machine.
func sourceLabel(from devstack.EdgeSource) string {
	text := progress.ShortCommit(from.Commit)
	if from.Branch != "" {
		text = from.Branch + "@" + text
	}
	return text + " of " + from.Edge
}

// patchBase is the commit of the mirrored branch this repository's history shares with the hub's mirror: the point the hub
// recreates the tree at, and the diff is taken from. When the mirror is ahead of this repository, which may have no access to the
// origin to catch up, ask gives the hub this history and gets the newest commit the mirror has.
func patchBase(ctx context.Context, dir string, found debugResult, ask func([]string) (string, error)) (string, error) {
	git := func(args ...string) (string, error) {
		out, err := devstack.Exec(ctx, dir, nil, nil, append([]string{"git"}, args...)...)
		return strings.TrimSpace(string(out)), err
	}
	if _, err := git("cat-file", "-e", found.Mirror+"^{commit}"); err != nil {
		history, err := git("rev-list", "--max-count="+strconv.Itoa(maxHistory), "HEAD")
		if err != nil {
			return "", err
		}
		if base, err := ask(strings.Fields(history)); err != nil || base != "" {
			return base, err
		}
		return "", fmt.Errorf("the hub's mirror of %s is at %s, which this repository does not have: fetch origin and rebase onto origin/%s", found.Branch, progress.ShortCommit(found.Mirror), found.Branch)
	}
	base, err := git("merge-base", "HEAD", found.Mirror)
	if err != nil || !baseCommit.MatchString(base) {
		return "", fmt.Errorf("this repository shares no history with the hub's mirror of %s: rebase onto origin/%s", found.Branch, found.Branch)
	}
	return base, nil
}

// workingPatch is everything that differs from base in this working copy (committed after base, staged, unstaged and new files
// that are not ignored). It uses a private index, so the repository's own index and files stay as they are.
func workingPatch(ctx context.Context, dir, base string, warnings io.Writer) (patch []byte, files int, err error) {
	tmp, err := os.MkdirTemp("", "gitsi-patch-")
	if err != nil {
		return nil, 0, err
	}
	defer os.RemoveAll(tmp)
	index := map[string]string{"GIT_INDEX_FILE": filepath.Join(tmp, "index")}
	git := func(args ...string) ([]byte, error) {
		return devstack.Exec(ctx, dir, index, nil, append([]string{"git", "-c", "core.safecrlf=false"}, args...)...)
	}
	if _, err := git("read-tree", "HEAD"); err != nil {
		return nil, 0, fmt.Errorf("read the working copy: %w", err)
	}
	untracked, err := git("ls-files", "--others", "--exclude-standard", "-z")
	if err != nil {
		return nil, 0, fmt.Errorf("read the working copy: %w", err)
	}
	add := []string{"add", "-A", "--", "."}
	for _, name := range strings.Split(string(untracked), "\x00") {
		if nested, ok := strings.CutSuffix(name, "/"); ok { // another repository inside this one
			fmt.Fprintf(warnings, "warning: %s is another Git repository inside the working copy: it is left out\n", nested)
			add = append(add, ":(exclude,literal)"+nested)
		}
	}
	if _, err := git(add...); err != nil {
		return nil, 0, fmt.Errorf("read the working copy: %w", err)
	}
	patch, err = git("diff", "--cached", "--binary", "--no-color", "--no-ext-diff", "--no-renames",
		"--no-textconv", "--no-relative", "--src-prefix=a/", "--dst-prefix=b/", base) // what git apply reads, whatever the user set
	if err != nil {
		return nil, 0, fmt.Errorf("compute the changes: %w", err)
	}
	if len(bytes.TrimSpace(patch)) == 0 {
		return nil, 0, nil
	}
	names, err := git("diff", "--cached", "--name-only", "-z", "--no-renames", base)
	if err != nil {
		return nil, 0, err
	}
	return patch, len(strings.FieldsFunc(string(names), func(r rune) bool { return r == 0 })), nil
}

func sendPatch(ctx context.Context, env *module.Env, patch []byte, project string) (string, error) {
	src := bytes.NewReader(patch)
	item, err := mailbox.NewItem(mailbox.File, patchName, src, int64(len(patch)))
	if err != nil {
		return "", err
	}
	conn, err := hubclient.Dial(ctx, env.Transport, mailbox.CapDrop)
	if err != nil {
		return "", err
	}
	defer conn.Close()
	client := mailbox.NewClient(conn.RW)
	client.Abort = func() { conn.Close() }
	stored, err := client.Put(ctx, item, src, env.Progress().Transfer("Changes", int64(len(patch)), "verifying on the hub"))
	if err != nil {
		return "", err
	}
	_ = policy.Audit(env.Config.Policy, "devstack.send", project+" patch "+stored.ID)
	return stored.ID, nil
}

// unansweredDevelop reports what a call without an answer left on the hub: the edge cannot know whether it ran, so it shows the
// hub's state and never runs it again by itself.
func unansweredDevelop(ctx context.Context, env *module.Env, action string, found debugResult, err error) error {
	if !hubop.Unanswered(err) || found.Project == "" {
		return err
	}
	if ctx.Err() != nil {
		return fmt.Errorf("devstack %s stopped before the hub answered: its change may be unfinished: %w", action, err)
	}
	ask, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	var state devstack.State
	if serr := remote(ask, env, request{Verb: "status", Project: found.Project, Environment: found.Environment}, &state); serr != nil {
		return fmt.Errorf("devstack %s got no answer from the hub, and asking for its state failed too (%v): %w", action, serr, err)
	}
	if perr := printState(env, state, env.JSON); perr != nil {
		return perr
	}
	return fmt.Errorf("devstack %s got no answer from the hub; the state above is the hub's current one, and nothing was run again: %w", action, err)
}
