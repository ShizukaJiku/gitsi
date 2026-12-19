package devstack

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/par"
)

func (e Engine) checkout(ctx context.Context, name, commit string) (string, error) {
	repo := e.Manifest.Repositories[name]
	origin, ref := repo.Origin, "refs/heads/"+repo.Branch
	if e.Bridge != "" {
		origin, ref = e.mirrorLocation(name)
	} else if repo.Path != "" {
		origin = filepath.Join(e.Source, repo.Path)
	}
	dest := filepath.Join(e.Work, "checkouts", name, commit)
	if err := os.MkdirAll(dest, 0o700); err != nil {
		return "", err
	}
	git := func(args ...string) ([]byte, error) {
		options := append([]string{"-c", "safe.directory=" + filepath.ToSlash(dest)}, args...)
		return e.Run(ctx, dest, nil, nil, gitCommand(options...)...)
	}
	if head, err := git("rev-parse", "--verify", "HEAD"); err == nil && strings.TrimSpace(string(head)) == commit {
		_, err = git("reset", "--hard", commit)
		if err == nil {
			_, err = git("clean", "-fdx")
		}
		return dest, err
	}
	if _, err := git("init", "--quiet"); err != nil {
		return "", err
	}
	fetch := []string{"fetch", "--quiet", "--no-tags"}
	if e.Bridge != "" { // the branch of the mirror may be ahead of the commit this deployment keeps
		ref = commit
		fetch = append(fetch, "--upload-pack", "git -c uploadpack.allowAnySHA1InWant=true upload-pack")
	}
	if _, err := git(append(fetch, "--", origin, ref)...); err != nil {
		return "", fmt.Errorf("%s: cannot fetch %s: %w", name, ref, err)
	}
	if head, err := git("rev-parse", "--verify", "FETCH_HEAD^{commit}"); err != nil || strings.TrimSpace(string(head)) != commit {
		return "", fmt.Errorf("%s: %s changed after confirming commit %s", name, ref, commit)
	}
	_, err := git("checkout", "--quiet", "--force", "--detach", commit)
	return dest, err
}

func hashInputs(dir string, inputs []string) (string, error) {
	h := sha256.New()
	root, err := os.OpenRoot(dir)
	if err != nil {
		return "", err
	}
	defer root.Close()
	for _, input := range inputs {
		err := fs.WalkDir(root.FS(), input, func(path string, entry fs.DirEntry, err error) error {
			if err != nil || entry.IsDir() {
				return err
			}
			if !entry.Type().IsRegular() {
				return fmt.Errorf("%s: project inputs must be regular files", path)
			}
			file, err := root.Open(path)
			if err != nil {
				return err
			}
			defer file.Close()
			info, err := file.Stat()
			if err != nil {
				return err
			}
			fmt.Fprintf(h, "%q:%o:%d:", path, info.Mode().Perm(), info.Size())
			_, err = io.Copy(h, file)
			return err
		})
		if err != nil {
			return "", err
		}
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func fingerprint(value any) string {
	data, _ := json.Marshal(value)
	return fmt.Sprintf("%x", sha256.Sum256(data))
}

// buildJob is an image that has to be built, with what identifies its inputs.
type buildJob struct {
	item     Planned
	c        Component
	key      string
	parts    map[string]string
	revision string
	tree     WorktreeVersion
	local    bool
	number   int
	reason   string
}

// newBuildJob identifies the image a component's own recipe would build for the plan.
func (e Engine) newBuildJob(p Plan, item Planned, hashes map[string]string) (buildJob, error) {
	c := e.Manifest.Components[item.Name]
	input, err := e.buildInputHash(c.Build, hashes)
	if err != nil {
		return buildJob{}, err
	}
	job := buildJob{item: item, c: c, revision: p.Revisions[c.Repo]}
	job.tree, job.local = p.Worktrees[c.Repo]
	job.parts = map[string]string{"recipe": shortHash(c.Build), "image": c.Image, "revision": job.revision, "branch": item.Branch, "inputs": input}
	for name, value := range e.buildToolInputs(c.Build) {
		job.parts["tool "+name] = shortHash(value)
	}
	if job.local {
		job.parts["worktree"] = shortHash(job.tree)
	}
	job.key = fingerprint(job.parts)
	return job, nil
}

// jobReason says why the image has to be built, "" when the recorded one still serves.
func (e Engine) jobReason(ctx context.Context, s *State, job buildJob, checkOnly bool) string {
	reason := e.buildReason(ctx, s, job.item.Name, job.c.Image, job.key, checkOnly)
	if reason == "build inputs changed" {
		reason += changedParts(s.BuildParts[job.item.Name], job.parts)
	}
	return reason
}

// composeReason is jobReason for an image that Compose builds; without a key its inputs are unknown.
func (e Engine) composeReason(ctx context.Context, s *State, name, image, key string, checkOnly bool) string {
	if key == "" {
		return "build context cannot be fingerprinted"
	}
	return e.buildReason(ctx, s, name, image, key, checkOnly)
}

// buildParallel is how many images are built at once on this machine (GITSI_DEVSTACK_PARALLEL).
func buildParallel() int {
	if n, err := strconv.Atoi(os.Getenv("GITSI_DEVSTACK_PARALLEL")); err == nil && n >= 1 && n <= 16 {
		return n
	}
	// Maven is CPU-bound: half the cores, between 2 and 4 (each build also holds about a gigabyte)
	return min(max(runtime.NumCPU()/2, 2), 4)
}

// mavenLocks makes Maven processes that run at once lock the repository they share, artifact by artifact, and wait up to 6 s for a
// lock file another one holds (by default they give up after a quarter of a second). Maven ignores a name it does not know, so
// a mistake here shows only as "after 5 attempts; giving up" in a build's log.
const mavenLocks = "-Daether.syncContext.named.factory=file-lock -Daether.syncContext.named.nameMapper=file-gav" +
	" -Daether.named.file-lock.attempts=60 -Daether.named.file-lock.sleepMillis=100 -Daether.named.file-lock.deleteLockFiles=false"

// build builds the images whose inputs changed and records them.
func (e Engine) build(ctx context.Context, p Plan, s *State) error {
	started := time.Now()
	var built, reused, held int
	defer func() {
		e.report(fmt.Sprintf("Images: %d reused, %d built, %d held in %s", reused, built, held, time.Since(started).Round(time.Millisecond)))
	}()
	var mu sync.Mutex // the progress lines, and the state while builds run
	if progress := e.Progress; progress != nil {
		var out sync.Mutex
		e.Progress = func(message string) {
			out.Lock()
			defer out.Unlock()
			progress(message)
		}
	}
	var builds []Planned
	for _, item := range p.Components {
		if strings.HasPrefix(item.Action, "build image and ") {
			builds = append(builds, item)
		}
	}
	// first, one at a time: what Compose builds itself, and which of the others changed
	var groups [][]buildJob // builds of one repository share its folder: they go one after another
	byRepo := map[string]int{}
	composeModels := map[string]composeModel{}
	for name, group := range p.effectiveGroups {
		if group.digest != "" {
			composeModels[name] = group.model
		}
	}
	inputHashes := map[string]string{}
	// read at once to decide; what is built afterwards is looked up again
	known := e
	if len(builds) > 1 {
		known.images, _ = e.localImages(ctx)
	}
	for i, item := range builds {
		c := e.Manifest.Components[item.Name]
		if c.Build == nil && p.Services[item.Name].Hold {
			held++
			continue
		}
		if c.Build == nil {
			image, key := e.composeBuildIdentity(ctx, c, composeModels)
			reason := known.composeReason(ctx, s, item.Name, image, key, false)
			if reason == "" {
				reused++
				continue
			}
			e.report(fmt.Sprintf("Build %d/%d: %s (Docker Compose) - %s", i+1, len(builds), item.Name, reason))
			args := append(append([]string{"build"}, e.proxyBuildArgs()...), c.Service)
			if _, err := e.compose(ctx, c, args...); err != nil {
				return componentFailure(item.Name, fmt.Errorf("compose build: %w", err))
			}
			built++
			if key != "" {
				if err := e.recordBuild(s, item.Name, image, key, e.imageID(ctx, image)); err != nil {
					return err
				}
			}
			continue
		}
		job, err := e.newBuildJob(p, item, inputHashes)
		if err != nil {
			return fmt.Errorf("%s: %w", item.Name, err)
		}
		if p.buildInputs != nil && c.Repo != "" {
			p.buildInputs[item.Name] = job.parts["inputs"]
		}
		if p.Services[item.Name].Hold {
			held++
			continue
		}
		job.number = i + 1
		if job.reason = known.jobReason(ctx, s, job, false); job.reason == "" {
			reused++
			continue
		}
		if n, ok := byRepo[c.Repo]; ok && c.Repo != "" {
			groups[n] = append(groups[n], job)
			continue
		}
		byRepo[c.Repo] = len(groups)
		groups = append(groups, []buildJob{job})
	}

	limit := buildParallel()
	jobs := 0
	for _, g := range groups {
		jobs += len(g)
	}
	// Compiling needs this machine's processor and memory; putting a finished jar in an image hardly does. A Maven build gives its
	// turn back as soon as the jar exists, so up to half as many images more are in progress.
	e.buildSlots = make(chan struct{}, limit)
	live := newLiveSet(jobs, "built")
	defer live.watch(e.report)()
	return par.Each(ctx, limit+limit/2, len(groups), func(ctx context.Context, g int) error {
		dir := e.Source
		first := groups[g][0]
		if first.c.Repo != "" {
			var err error
			if first.local {
				dir, err = os.MkdirTemp(e.Work, "build-worktree-")
				if err == nil {
					defer os.RemoveAll(dir)
					err = e.snapshotWorktree(ctx, e.Worktrees[first.c.Repo], dir, first.tree)
				}
			} else {
				dir, err = e.checkout(ctx, first.c.Repo, first.revision)
			}
			if err != nil {
				return componentFailure(first.item.Name, err)
			}
		}
		for _, job := range groups[g] {
			item, c := job.item, job.c
			tool := "Docker"
			if len(c.Build.Command) != 0 {
				tool = "custom command"
			}
			if c.Build.Maven != nil {
				tool = "Maven and Docker"
			}
			e.report(fmt.Sprintf("Build %d/%d: %s (%s) - %s", job.number, len(builds), item.Name, tool, job.reason))
			e.report(live.start(item.Name))
			begin := time.Now()
			env := e.runtimeEnv()
			env["GITSI_DEVSTACK_REPO"], env["GITSI_DEVSTACK_COMPONENT"] = dir, item.Name
			env["GITSI_DEVSTACK_IMAGE"], env["GITSI_DEVSTACK_COMMIT"], env["GITSI_DEVSTACK_BRANCH"] = c.Image, job.revision, item.Branch
			env["GITSI_DEVSTACK_DIRTY"] = strconv.FormatBool(job.local && job.tree.Dirty)
			e.proxyEnv(env)
			if limit > 1 {
				// Maven processes share the local repository: lock it per artifact (Maven 3.9; older ones ignore it)
				env["MAVEN_ARGS"] = strings.TrimSpace(os.Getenv("MAVEN_ARGS") + " " + mavenLocks)
			}
			if err := e.runBuild(ctx, c.Build, env); err != nil {
				return componentFailure(item.Name, fmt.Errorf("build of %s failed: %w", c.Image, err))
			}
			id := e.imageID(ctx, c.Image)
			e.report(fmt.Sprintf("Built %s in %s", item.Name, time.Since(begin).Round(time.Millisecond)))
			e.report(live.finish(item.Name))
			mu.Lock()
			built++
			if s.BuildParts == nil {
				s.BuildParts = map[string]map[string]string{}
			}
			s.BuildParts[item.Name] = job.parts
			err := e.recordBuild(s, item.Name, c.Image, job.key, id)
			mu.Unlock()
			if err != nil {
				return err
			}
		}
		return nil
	})
}

func (e Engine) runStep(ctx context.Context, step Step) error {
	if step.Network != nil {
		return e.ensureNetwork(ctx, *step.Network)
	}
	if len(step.Check) > 0 {
		if _, err := e.Run(ctx, e.Source, e.runtimeEnv(), nil, step.Check...); err == nil {
			return nil
		}
	}
	_, err := e.Run(ctx, e.Source, e.runtimeEnv(), nil, step.Command...)
	return err
}
