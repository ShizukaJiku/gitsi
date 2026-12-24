package devstackcmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/devstack"
	"github.com/ShizukaJiku/gitsi/internal/fsx"
	"github.com/ShizukaJiku/gitsi/internal/hubop"
	"github.com/ShizukaJiku/gitsi/internal/ident"
	"github.com/ShizukaJiku/gitsi/internal/machines"
	"github.com/ShizukaJiku/gitsi/internal/mailbox"
	"github.com/ShizukaJiku/gitsi/internal/module"
	"github.com/ShizukaJiku/gitsi/internal/policy"
	"github.com/ShizukaJiku/gitsi/internal/progress"
	"github.com/ShizukaJiku/gitsi/internal/watch"
)

// debugArgs is the request of devstack.develop: an edge asks the hub to build its uncommitted source and replace the service that
// repository belongs to (debug, or deploy without a debugger), or to restore the previous deployment (undo) or the mirror's (follow). Nothing in it is a path or a command: the hub takes every path from its own layout.
type debugArgs struct {
	Action  string   `json:"action,omitempty"` // debug (default), deploy, undo or follow
	Project string   `json:"project,omitempty"`
	Service string   `json:"service,omitempty"`
	Repos   []string `json:"repos"`           // the names the edge's repository goes by (folder, remotes, gitsi.devstackRepo)
	Edge    string   `json:"edge"`            // the edge's identity, user@machine
	Base    string   `json:"base,omitempty"`  // commit of the mirrored branch the patch is relative to
	Patch   string   `json:"patch,omitempty"` // mailbox item with the patch (git diff --binary); empty = committed source only
	Port    int      `json:"port,omitempty"`  // debugger port on the hub (0 = automatic)
	Via     string   `json:"via,omitempty"`   // edge whose build proxy to use
	NoProxy bool     `json:"no_proxy,omitempty"`
	Resolve bool     `json:"resolve,omitempty"` // only choose the service and report what the mirror has
	Commits []string `json:"commits,omitempty"` // with Resolve: the edge's history from the newest, to find the Base in the mirror
	Branch  string   `json:"branch,omitempty"`  // the edge's own branch and commit, for the record
	Head    string   `json:"head,omitempty"`
}

// debugResult answers devstack.develop. With Candidates the edge must choose one and ask again.
type debugResult struct {
	Candidates  []debugCandidate `json:"candidates,omitempty"`
	Project     string           `json:"project,omitempty"`
	Environment string           `json:"environment,omitempty"`
	Service     string           `json:"service,omitempty"`
	Repo        string           `json:"repo,omitempty"`
	Branch      string           `json:"branch,omitempty"`
	Mirror      string           `json:"mirror,omitempty"` // the mirror's commit for the branch (Resolve)
	Base        string           `json:"base,omitempty"`   // the newest of Commits that the mirror has
	Port        int              `json:"port,omitempty"`
	Commit      string           `json:"commit,omitempty"`
	Dirty       bool             `json:"dirty,omitempty"`
}

type debugCandidate struct {
	Project     string `json:"project"`
	Service     string `json:"service"`
	Environment string `json:"environment"`
}

var (
	repoName   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,99}$`)
	baseCommit = regexp.MustCompile(`^[0-9a-f]{40}([0-9a-f]{24})?$`)
)

func (a debugArgs) validate() error {
	if a.Action == "" {
		a.Action = "debug"
	}
	bad := !buildsSource(a.Action) && a.Action != "undo" && a.Action != "follow" || a.Project != "" && !projectName.MatchString(a.Project) || a.Service != "" && !projectName.MatchString(a.Service) ||
		len(a.Repos) == 0 && (a.Project == "" || a.Service == "") || len(a.Repos) > 16 || !ident.Named(a.Edge) ||
		a.Base != "" && !baseCommit.MatchString(a.Base) || a.Patch != "" && !mailboxID.MatchString(a.Patch) ||
		len(a.Commits) > maxHistory || a.Head != "" && !baseCommit.MatchString(a.Head) || len(a.Branch) > 255 || watch.Printable(a.Branch, 255) != a.Branch ||
		a.Port != 0 && (a.Port < 1024 || a.Port > 65535) || a.Via != "" && !ident.Named(a.Via)
	for _, r := range a.Repos {
		bad = bad || !repoName.MatchString(r)
	}
	for _, c := range a.Commits {
		bad = bad || !baseCommit.MatchString(c)
	}
	if !a.Resolve && buildsSource(a.Action) && a.Base == "" {
		bad = true
	}
	if bad {
		return invalidRequest("invalid devstack debug request")
	}
	return nil
}

// buildsSource reports whether an action builds the working copy it is run from.
func buildsSource(action string) bool { return action == "debug" || action == "deploy" }

// maxHistory is how many of its commits an edge sends to find the one its history shares with the hub's mirror.
const maxHistory = 1000

// develop chooses the service and, for debug, rebuilds the edge's tree on the hub and deploys it with the JVM debugger.
func developOp(ctx context.Context, env *module.Env, raw json.RawMessage, emit func(hubop.Event)) (reply any, err error) {
	var a debugArgs
	if err := hubop.Args(raw, &a); err != nil {
		return nil, err
	}
	if err := a.validate(); err != nil {
		return nil, err
	}
	if a.Action == "" {
		a.Action = "debug"
	}
	projects, err := loadedProjects(env)
	if err != nil {
		return nil, err
	}
	names := map[string]bool{}
	for _, r := range a.Repos {
		names[strings.ToLower(r)] = true
	}
	matches := matchServices(projects, a.Project, a.Service, names, len(names) > 0)
	switch len(matches) {
	case 0:
		return nil, fmt.Errorf("no applied service is built from %s: list them with gitsi devstack projects and pick one with gitsi devstack %s --project P --service S", strings.Join(a.Repos, ", "), a.Action)
	case 1:
	default:
		var result debugResult
		for _, m := range matches {
			result.Candidates = append(result.Candidates, debugCandidate{m.project.Name, m.item.Name, m.project.Environment})
		}
		return result, nil
	}
	chosen := matches[0]
	lay, err := env.HubLayout(ctx)
	if err != nil {
		return nil, err
	}
	if !a.Resolve {
		// the edge's watch (if it runs) tells its user how this ended
		defer func() {
			n := watch.Notice{Edge: a.Edge, Type: watch.EvDevstack, Name: chosen.project.Name + "/" + chosen.item.Name}
			if err != nil {
				n.Type, n.Detail = watch.EvDevstackFailed, err.Error()
			}
			_ = watch.PostNotice(watch.NoticeDir(lay.Home), n)
		}()
	}
	e := devstack.Engine{Work: chosen.project.work, Run: devstack.ExecOn("hub"), DockerContext: "default", Gateway: hubGateway, Bridge: filepath.FromSlash(lay.Repos),
		Progress: func(message string) { emit(hubop.Event{Type: "progress", Message: message}) }}
	branch, mirror, err := e.MirrorHead(ctx, chosen.item.Repo)
	if err != nil {
		return nil, err
	}
	result := debugResult{Project: chosen.project.Name, Environment: chosen.project.Environment, Service: chosen.item.Name,
		Repo: chosen.item.Repo, Branch: branch, Mirror: mirror}
	if a.Resolve {
		if len(a.Commits) > 0 {
			result.Base, err = e.MirrorBase(ctx, chosen.item.Repo, a.Commits)
		}
		return result, err
	}
	// like hubRun: Docker's credential store does not open from an SSH session, and a build pulls base images
	if err := useSessionDockerConfig(env); err != nil {
		return nil, fmt.Errorf("prepare Docker's configuration for the SSH session: %w", err)
	}
	var patch []byte
	if a.Patch != "" && buildsSource(a.Action) {
		if patch, err = readPatch(&mailbox.Store{Root: filepath.FromSlash(lay.Mailbox)}, a.Patch); err != nil {
			return nil, err
		}
	}
	if !a.NoProxy && a.Action != "undo" {
		if e.Proxy, err = hubProxy(machines.Of(env.Config).Name(a.Via)); err != nil {
			return nil, err
		}
	}
	dir := ""
	if buildsSource(a.Action) {
		// the source has one folder per edge and repository, and Develop reads it until it ends
		release, err := fsx.Lock(filepath.Join(chosen.project.work, ".source.lock"), 0)
		if err != nil {
			return nil, fmt.Errorf("another debug or deploy of %s: %w", chosen.project.Name, err)
		}
		defer release()
		emit(hubop.Event{Type: "progress", Message: "Preparing the edge's source on the hub"})
		if dir, err = e.PatchedTree(ctx, a.Edge, chosen.item.Repo, a.Base, patch); err != nil {
			return nil, err
		}
		_ = policy.Audit(env.Config.Policy, "devstack."+a.Action, fmt.Sprintf("%s %s/%s base %s patch %d bytes", a.Edge, result.Project, result.Service, progress.ShortCommit(a.Base), len(patch)))
	} else {
		_ = policy.Audit(env.Config.Policy, "devstack."+a.Action, fmt.Sprintf("%s %s/%s", a.Edge, result.Project, result.Service))
	}
	devstack.Holder = "edge " + a.Edge + ": " + a.Action
	bound, cancel := context.WithTimeout(ctx, 2*time.Hour)
	defer cancel()
	request := devstack.Development{Action: a.Action, Service: chosen.item.Name, Repository: chosen.item.Repo, Worktree: dir, Port: a.Port}
	if a.Head != "" {
		request.From = &devstack.EdgeSource{Edge: a.Edge, Branch: a.Branch, Commit: a.Head}
	}
	s, err := e.Develop(bound, request)
	if err != nil {
		return nil, err
	}
	version := s.Applied.ServiceSource(chosen.item)
	result.Port, result.Commit = version.DebugPort, version.Commit
	result.Dirty = version.Worktree != nil && version.Worktree.Dirty
	return result, nil
}

// readPatch takes the patch the edge left in the mailbox: once read and verified, or refused, it is removed, so uncommitted
// source does not stay on the hub looking like something its user was sent.
func readPatch(store *mailbox.Store, id string) ([]byte, error) {
	f, it, err := store.Open(mailbox.Inbox, id)
	if err != nil {
		return nil, err
	}
	if it.Kind != mailbox.File || it.Name != patchName || it.Enc != "" {
		f.Close()
		return nil, errors.New("mailbox item is not a devstack patch")
	}
	defer func() {
		f.Close() // Windows does not remove an open file
		_ = store.Remove(mailbox.Inbox, id)
	}()
	if it.Size > devstack.MaxPatch {
		return nil, fmt.Errorf("the patch is %s; the limit is %s: commit or exclude generated files", progress.Bytes(it.Size), progress.Bytes(devstack.MaxPatch))
	}
	if err := mailbox.Verify(it, f); err != nil {
		return nil, err
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	return io.ReadAll(io.LimitReader(f, devstack.MaxPatch+1))
}

// patchName is the mailbox name of an edge's patch.
const patchName = "devstack-patch.diff"
