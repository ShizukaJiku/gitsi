package remote

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/ShizukaJiku/gitsi/internal/cleanup"
	"github.com/ShizukaJiku/gitsi/internal/gitx"
	"github.com/ShizukaJiku/gitsi/internal/hubop"
	"github.com/ShizukaJiku/gitsi/internal/layout"
	"github.com/ShizukaJiku/gitsi/internal/mailbox"
	"github.com/ShizukaJiku/gitsi/internal/mailview"
	"github.com/ShizukaJiku/gitsi/internal/module"
	"github.com/ShizukaJiku/gitsi/internal/policy"
	"github.com/ShizukaJiku/gitsi/internal/safe"
	"github.com/ShizukaJiku/gitsi/internal/watch"
)

// runRef is the bridge's hidden ref that carries the snapshot of the edge's folder for `run -repo`: it is not a branch, so it
// does not show up in clones or mix with anything; each run replaces it. The hub is then asked for that commit by its hash, so
// two edges never run each other's snapshot.
const runRef = "refs/gitsi/run"

// snapshotRunner builds the snapshot with its own environment variables (temporary index, fixed author). A variable for tests.
var snapshotRunner = gitx.EnvRunner

// repoRun is a repo's working clone on the hub, holding the folder the edge sent as commit.
type repoRun struct{ work, name, commit string }

// prepareRepo takes the edge's folder as is (uncommitted changes and new files included, honoring .gitignore) to the repo's
// working clone on the hub. It touches neither the user's index or branch nor the bridge's branches.
func prepareRepo(ctx context.Context, env *module.Env) (run repoRun, err error) {
	g := gitx.New("")
	root, err := g.Root(ctx)
	if err != nil {
		return run, errors.New("-repo is used inside a Git repo shared with the hub (gitsi share)")
	}
	g.Dir = root
	rn := env.Config.RemoteName
	prefix := env.Config.Hub.HostAlias() + ":"
	url, err := g.RemoteURL(ctx, rn, prefix)
	if err != nil {
		return run, fmt.Errorf("this repo is not on the hub (it has no '%s' remote): gitsi share", rn)
	}
	if !strings.HasPrefix(url, prefix) {
		return run, fmt.Errorf("the '%s' remote (%s) does not point to gitsi's bridge (%s...)", rn, url, prefix)
	}
	name := strings.TrimSuffix(path.Base(strings.TrimPrefix(url, prefix)), ".git")
	if err := safe.Name("repo name", name); err != nil {
		return run, err
	}
	lay, err := env.HubLayout(ctx)
	if err != nil {
		return run, err
	}
	// the push goes where the remote points and the hub prepares from its own bridge: both must be the same repo
	bridge := path.Join(lay.Repos, name+".git")
	inBridge := func(url string) bool { return strings.EqualFold(path.Clean(strings.TrimPrefix(url, prefix)), bridge) }
	// a remote of before the hub changed machine reaches it through the rule gitsi left in git (provision.redirectRemotes)
	if used, _ := g.Out(ctx, "remote", "get-url", "--push", rn); !inBridge(url) && !inBridge(used) {
		return run, fmt.Errorf("the '%s' remote points to %s, but the hub keeps %s at %s: run gitsi share again to point it there",
			rn, strings.TrimPrefix(url, prefix), name, bridge)
	}
	// preparing the clone makes it equal to the edge's folder: if a job is still running there, its files would change under it
	if id, err := runningIn(ctx, env, workDir(lay, name)); err != nil {
		return run, err
	} else if id != "" {
		return run, busyJob(id, name)
	}
	sha, err := snapshot(ctx, root)
	if err != nil {
		return run, err
	}
	if _, err := g.Out(ctx, "push", "--quiet", "--no-verify", "--force", rn, sha+":"+runRef); err != nil {
		return run, fmt.Errorf("could not send the folder to the hub: %w", err)
	}
	var ready prepareResult
	if err := env.CallHub(ctx, "run.prepare", prepareArgs{Name: name, Commit: sha}, &ready, nil); err != nil {
		return run, err
	}
	return repoRun{work: ready.Work, name: name, commit: sha}, nil
}

func busyJob(id, name string) error {
	return fmt.Errorf("job %s is still running in %s's working clone: wait for it to end (gitsi job logs %s -f) or stop it (gitsi job stop %s)", id, name, id, id)
}

// workDir is a repo's working clone on the hub: both sides derive it from the hub's layout.
func workDir(lay layout.Layout, name string) string { return path.Join(lay.Home, "work", name) }

// snapshot returns a commit with the folder's current state (what `git add -A` + commit would do) without touching the user's
// index: it uses a copy of it, removed at the end, so what is only staged (an ignored file added with -f, an executable bit) goes too. The author is fixed so it does not depend on git's configuration.
func snapshot(ctx context.Context, root string) (string, error) {
	f, err := os.CreateTemp("", "gitsi-index-*")
	if err != nil {
		return "", err
	}
	idx := f.Name()
	f.Close()
	os.Remove(idx) // git creates the index; an empty file is not a valid index
	defer os.Remove(idx)
	g := &gitx.Git{Dir: root, Run: snapshotRunner("GIT_INDEX_FILE="+idx,
		"GIT_AUTHOR_NAME=gitsi", "GIT_AUTHOR_EMAIL=gitsi@localhost", "GIT_COMMITTER_NAME=gitsi", "GIT_COMMITTER_EMAIL=gitsi@localhost")}
	parent := []string{}
	if head, err := g.Out(ctx, "rev-parse", "--verify", "--quiet", "HEAD"); err == nil && head != "" {
		parent = []string{"-p", head}
	}
	if copied, err := copyIndex(ctx, root, idx); err != nil {
		return "", fmt.Errorf("could not read the repo's index: %w", err)
	} else if !copied && len(parent) > 0 {
		if _, err := g.Out(ctx, "read-tree", "HEAD"); err != nil {
			return "", err
		}
	}
	if err := unhideEdits(ctx, g, root); err != nil {
		return "", err
	}
	if _, err := g.Out(ctx, "add", "--all"); err != nil {
		return "", fmt.Errorf("could not build the folder's snapshot: %w", err)
	}
	tree, err := g.Out(ctx, "write-tree")
	if err != nil {
		return "", err
	}
	return g.Out(ctx, append(append([]string{"commit-tree", tree}, parent...), "-m", "gitsi run -repo")...)
}

// unhideEdits clears, in the index of g, the flags that make git ignore the edits of a file (skip-worktree, assume-unchanged). A file
// that is not on disk keeps them: a sparse checkout left it out.
func unhideEdits(ctx context.Context, g *gitx.Git, root string) error {
	list, err := g.Out(ctx, "ls-files", "-v", "-z")
	if err != nil {
		return err
	}
	var hidden []string
	for entry := range strings.SplitSeq(list, "\x00") {
		tag, name, ok := strings.Cut(entry, " ")
		if !ok || tag != "S" && tag == strings.ToUpper(tag) {
			continue
		}
		if _, err := os.Lstat(filepath.Join(root, name)); err == nil {
			hidden = append(hidden, name)
		}
	}
	for names := range slices.Chunk(hidden, 50) { // a command line has a limit
		for _, flag := range []string{"--no-skip-worktree", "--no-assume-unchanged"} { // git takes one at a time
			if _, err := g.Out(ctx, append([]string{"update-index", flag, "--"}, names...)...); err != nil {
				return err
			}
		}
	}
	return nil
}

// copyIndex copies root's index to dest, and says whether there is one. It keeps its date: git compares it with the files' to know which
// ones changed in the same instant.
func copyIndex(ctx context.Context, root, dest string) (bool, error) {
	source, err := gitx.New(root).Out(ctx, "rev-parse", "--git-path", "index")
	if err != nil {
		return false, err
	}
	if !filepath.IsAbs(source) {
		source = filepath.Join(root, source)
	}
	info, err := os.Stat(source)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	b, err := os.ReadFile(source)
	if err == nil {
		err = os.WriteFile(dest, b, 0o600)
	}
	if err == nil {
		err = os.Chtimes(dest, info.ModTime(), info.ModTime())
	}
	return err == nil, err
}

// runningIn returns the id of a job still running in the hub folder dir ("" when there is none).
func runningIn(ctx context.Context, env *module.Env, dir string) (string, error) {
	jobs, err := hubJobs(ctx, env)
	if err != nil {
		return "", err
	}
	for _, j := range jobs {
		if j.State == "running" && cleanup.Inside(j.Cwd, dir) {
			return j.ID, nil
		}
	}
	return "", nil
}

// repoCwd serves the -repo option of run and job start: it prepares the working clone, whose folder is the cwd.
func repoCwd(ctx context.Context, env *module.Env, cwd string) (repoRun, error) {
	if cwd != "" {
		return repoRun{}, errors.New("-repo already chooses the folder on the hub (the repo's working clone): it does not combine with -cwd")
	}
	run, err := prepareRepo(ctx, env)
	if err != nil {
		return run, err
	}
	if !env.Quiet {
		fmt.Fprintf(env.Stderr, "%s: folder sent; on the hub: %s\n", run.name, run.work)
	}
	return run, nil
}

// checkGetPath validates the -get path: relative to the working clone and never leaving it.
func checkGetPath(rel string) error {
	clean := path.Clean(strings.ReplaceAll(rel, "\\", "/"))
	if path.IsAbs(clean) || strings.Contains(clean, ":") || clean == ".." || strings.HasPrefix(clean, "../") {
		return fmt.Errorf("%q: it must be a relative path inside the hub's working folder (e.g. TestResults)", rel)
	}
	return nil
}

// notSentRe is the line in which send says that a folder has links (drop's leftOut).
var notSentRe = regexp.MustCompile(`(?m)^.* not sent: only files and folders are$`)

var getIDRe = regexp.MustCompile(`id ([0-9a-f]{16})`)

// getResult asks the hub to leave a path of the folder where a command ran in its outbox, and brings it to Downloads\gitsi with
// take. a names the folder (run -repo's working clone or a job's) and the path; work is that folder, for the messages.
func getResult(ctx context.Context, env *module.Env, a getArgs, work string, take Taker) error {
	var left leftItem
	a.For = mailview.Me()
	if err := env.CallHub(ctx, "run.get", a, &left, nil); err != nil {
		return err
	}
	if left.NoPath {
		return fmt.Errorf("there is no %s in the hub's working folder (%s)", a.Path, work)
	}
	if left.Note != "" {
		fmt.Fprintln(env.Stderr, watch.Printable(left.Note, 300))
	}
	dest, err := take(ctx, env, left.ID, cleanup.ReceiveDir())
	if err != nil {
		return err
	}
	fmt.Fprintf(env.Stdout, "Received: %s\n", dest)
	return nil
}

// The hub operations of run -repo and its -get (docs/HUB-OPS.md). The hub derives every folder from its own layout or its own
// job records and invokes git and gitsi directly.

type (
	prepareArgs struct {
		Name string `json:"name"` // the bridge repo: <repos>/<name>.git, cloned to <home>/work/<name>
		// Commit is the snapshot the edge pushed; an edge before 3.11 sends none and gets the last one pushed.
		Commit string `json:"commit,omitempty"`
	}
	prepareResult struct {
		Work string `json:"work"`
	}
	// getArgs names the folder with Repo (run -repo's working clone) or Job (the folder the job ran in), never with a path.
	getArgs struct {
		Repo string `json:"repo,omitempty"`
		Job  string `json:"job,omitempty"`
		Path string `json:"path"` // relative to that folder
		// Commit is what the run left in Repo's clone; an edge before 5.3.1 sends none.
		Commit string `json:"commit,omitempty"`
		// For is the edge asking (user@machine): with the shared mailbox what the hub leaves is for it only.
		For string `json:"for,omitempty"`
	}
	leftItem struct {
		ID     string `json:"id,omitempty"` // the outbox item
		NoPath bool   `json:"no_path,omitempty"`
		Note   string `json:"note,omitempty"` // what of the folder does not travel
	}
)

func runOps(list func(context.Context, *module.Env) ([]Job, error), send func(ctx context.Context, bin, target, to string) (string, error)) []module.HubOp {
	return []module.HubOp{
		{Name: "run.prepare", Feature: policy.Exec, Run: func(ctx context.Context, env *module.Env, raw json.RawMessage, _ func(hubop.Event)) (any, error) {
			var a prepareArgs
			if err := hubop.Args(raw, &a); err != nil {
				return nil, err
			}
			if err := invalid(safe.Name("repo name", a.Name)); err != nil {
				return nil, err
			}
			if a.Commit != "" && !commitRe.MatchString(a.Commit) {
				return nil, invalid(errors.New("invalid commit"))
			}
			lay, err := env.HubLayout(ctx)
			if err != nil {
				return nil, err
			}
			bridge, work := path.Join(lay.Repos, a.Name+".git"), workDir(lay, a.Name)
			if err := errors.Join(safe.Path("bridge", bridge), safe.Path("working clone", work)); err != nil {
				return nil, err
			}
			release, err := lockClone(work)
			if err != nil {
				return nil, err
			}
			defer release()
			// under the lock, which jobs.start takes too: no job can start between this look and the checkout
			jobs, err := list(ctx, env)
			if err != nil {
				return nil, err
			}
			for _, j := range jobs {
				if j.State == "running" && cleanup.Inside(j.Cwd, work) {
					return nil, busyJob(j.ID, a.Name)
				}
			}
			if err := prepareClone(ctx, bridge, work, a.Commit); err != nil {
				return nil, err
			}
			return prepareResult{Work: work}, nil
		}},
		// take, not exec: what it leaves in the outbox is on its way to the edge
		{Name: "run.get", Feature: policy.Take, Run: func(ctx context.Context, env *module.Env, raw json.RawMessage, _ func(hubop.Event)) (any, error) {
			var a getArgs
			if err := hubop.Args(raw, &a); err != nil {
				return nil, err
			}
			if err := invalid(checkGetArgs(a)); err != nil {
				return nil, err
			}
			lay, err := env.HubLayout(ctx)
			if err != nil {
				return nil, err
			}
			dir, commit := workDir(lay, a.Repo), a.Commit
			if a.Job != "" {
				j, err := jobWithFolder(ctx, env, list, a.Job)
				if err != nil {
					return nil, err
				}
				dir, commit = j.Cwd, j.Commit
			}
			if commit != "" { // no other run may be writing what this one brings
				release, err := lockClone(dir)
				if err != nil {
					return nil, err
				}
				defer release()
				if err := checkPrepared(dir, commit); err != nil {
					return nil, err
				}
			}
			if err := errors.Join(safe.Path("folder", dir), safe.Path("hub's gitsi", lay.Binary)); err != nil {
				return nil, err
			}
			target := path.Join(dir, path.Clean(strings.ReplaceAll(a.Path, "\\", "/")))
			if err := invalid(safe.Path("path to bring", target)); err != nil {
				return nil, err
			}
			to := ""
			// only to an admitted edge: send -to refuses any other, and -get must not fail for it (then it is for every edge)
			if env.Config.Mailbox.Shared && mailbox.ValidMachine(a.For) && a.For != mailbox.Hub && mailview.Known(env.Config, a.For) {
				to = a.For
			}
			out, err := send(ctx, lay.Binary, target, to)
			if os.IsNotExist(err) {
				return leftItem{NoPath: true}, nil
			}
			m := getIDRe.FindStringSubmatch(out)
			if m == nil {
				return nil, fmt.Errorf("could not leave it in the outbox: %s", strings.TrimSpace(out+" "+errText(err)))
			}
			return leftItem{ID: m[1], Note: notSentRe.FindString(out)}, nil
		}},
	}
}

// checkGetArgs validates a run.get request: one folder, named by a repo or a job, and a path that stays inside it.
func checkGetArgs(a getArgs) error {
	switch {
	case (a.Repo == "") == (a.Job == ""):
		return errors.New("run.get needs either repo or job")
	case a.Commit != "" && (a.Repo == "" || !commitRe.MatchString(a.Commit)):
		return errors.New("invalid commit")
	case a.Repo != "":
		if err := safe.Name("repo name", a.Repo); err != nil {
			return err
		}
	default:
		if err := checkID(a.Job); err != nil {
			return err
		}
	}
	return checkGetPath(a.Path)
}

// jobWithFolder is the record of a job of this hub that ran in a folder of its own.
func jobWithFolder(ctx context.Context, env *module.Env, list func(context.Context, *module.Env) ([]Job, error), id string) (Job, error) {
	jobs, err := list(ctx, env)
	if err != nil {
		return Job{}, err
	}
	for _, j := range jobs {
		if j.ID == id {
			if j.Cwd == "" {
				return Job{}, fmt.Errorf("job %s ran without its own folder", id)
			}
			return j, nil
		}
	}
	return Job{}, fmt.Errorf("there is no job %s on the hub", id)
}

func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
