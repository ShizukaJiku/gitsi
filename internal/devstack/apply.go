package devstack

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/fsx"
	"github.com/ShizukaJiku/gitsi/internal/par"
)

// State records the applied plan and enough progress to retry a failed selection.
type State struct {
	Applied          *Plan                        `json:"applied,omitempty"`
	Fingerprint      string                       `json:"fingerprint,omitempty"`       // of what Applied was deployed from; see resume
	FingerprintParts map[string]string            `json:"fingerprint_parts,omitempty"` // what it was made of, to say what changed
	Pending          *Plan                        `json:"pending,omitempty"`
	Stage            string                       `json:"stage,omitempty"`
	Failure          string                       `json:"failure,omitempty"`
	Component        string                       `json:"component,omitempty"`
	Restoration      string                       `json:"restoration,omitempty"`
	InProgress       bool                         `json:"in_progress,omitempty"`
	Kept             bool                         `json:"kept,omitempty"` // a failed up left its deployment running: see KeptFor
	retry            bool                         // this run continues a kept deployment
	Destinations     map[string]string            `json:"destinations,omitempty"`
	KeepsCommits     bool                         `json:"keeps_commits,omitempty"` // set by a hub that deploys a commit its mirror's branch moved on from
	MirrorNotices    map[string]MirrorRef         `json:"mirror_notices,omitempty"`
	Updated          time.Time                    `json:"updated,omitzero"`
	Source           string                       `json:"-"`
	PendingSource    string                       `json:"-"`
	Builds           map[string]string            `json:"-"`
	BuildParts       map[string]map[string]string `json:"build_parts,omitempty"` // what each recorded build key was made of, to say what changed
	Jobs             map[string]string            `json:"-"`
	restoredTags     map[string]string
	effective        string
	change           *transition
	mirrorSeen       map[string]MirrorRef
	previous         map[string]previousDeployment
	stopped          map[string][]string
}

type diskState struct {
	State
	Source        string                        `json:"source,omitempty"`
	PendingSource string                        `json:"pending_source,omitempty"`
	Builds        map[string]string             `json:"builds,omitempty"`
	Jobs          map[string]string             `json:"jobs,omitempty"`
	RestoredTags  map[string]string             `json:"restored_tags,omitempty"`
	Effective     string                        `json:"effective,omitempty"`
	Change        *transition                   `json:"transition,omitempty"`
	MirrorSeen    map[string]MirrorRef          `json:"mirror_seen,omitempty"`
	Previous      map[string]previousDeployment `json:"previous_deployments,omitempty"`
	Stopped       map[string][]string           `json:"stopped_containers,omitempty"`
}

// Status returns the last applied plan and any interrupted stage.
func (e Engine) Status() (State, error) {
	var disk diskState
	data, err := os.ReadFile(filepath.Join(e.Work, "state.json"))
	if err == nil {
		err = json.Unmarshal(data, &disk)
	}
	if err != nil && !os.IsNotExist(err) {
		return State{}, fmt.Errorf("read project state: %w", err)
	}
	disk.State.Source, disk.State.PendingSource, disk.State.Builds, disk.State.Jobs = disk.Source, disk.PendingSource, disk.Builds, disk.Jobs
	disk.State.effective, disk.State.change = disk.Effective, disk.Change
	disk.State.mirrorSeen = disk.MirrorSeen
	disk.State.restoredTags = disk.RestoredTags
	disk.State.previous = disk.Previous
	disk.State.stopped = disk.Stopped
	disk.State.InProgress = disk.Change != nil
	if disk.State.Builds == nil {
		disk.State.Builds = map[string]string{}
	}
	if disk.State.Jobs == nil {
		disk.State.Jobs = map[string]string{}
	}
	return disk.State, nil
}

func (e Engine) save(s *State) error {
	s.Updated = time.Now().UTC()
	s.InProgress = s.change != nil
	data, err := json.MarshalIndent(diskState{
		State: *s, Source: s.Source, PendingSource: s.PendingSource, Builds: s.Builds,
		Jobs: s.Jobs, Effective: s.effective, Change: s.change, MirrorSeen: s.mirrorSeen,
		Previous: s.previous, Stopped: s.stopped, RestoredTags: s.restoredTags,
	}, "", "  ")
	if err != nil {
		return err
	}
	return fsx.WriteFileAtomic(filepath.Join(e.Work, "state.json"), data, 0o600)
}

func (e Engine) stateStage(s *State, stage string, action func() error) (err error) {
	s.Stage, s.Failure, s.Component = stage, "", ""
	if err := e.save(s); err != nil {
		return err
	}
	if e.Stage != nil {
		defer e.Stage(stage)(&err)
	} else {
		e.report("Devstack stage: " + stage)
		begin := time.Now()
		defer func() { e.report(fmt.Sprintf("Stage %s took %s", stage, time.Since(begin).Round(time.Second))) }()
	}
	if err = action(); err != nil {
		s.Failure = err.Error()
		var component *componentError
		if errors.As(err, &component) {
			s.Component = component.name
		}
		return errors.Join(fmt.Errorf("%s: %w", stage, err), e.save(s))
	}
	return nil
}

type componentError struct {
	name string
	err  error
}

func (e *componentError) Error() string { return e.name + ": " + e.err.Error() }
func (e *componentError) Unwrap() error { return e.err }

func componentFailure(name string, err error) error {
	if err == nil {
		return nil
	}
	return &componentError{name, err}
}

// LoadPrivate reads environment values from the execution machine. Paths are never transferred.
func (e *Engine) LoadPrivate() error {
	env, err := e.environment()
	if err != nil {
		return err
	}
	e.Private = maps.Clone(env.Variables)
	if e.Private == nil {
		e.Private = map[string]string{}
	}
	if env.Private != "" {
		root, err := os.OpenRoot(e.Work)
		if os.IsNotExist(err) {
			return nil
		}
		if err != nil {
			return err
		}
		defer root.Close()
		raw, err := root.ReadFile(filepath.FromSlash(env.Private))
		if err == nil {
			private, err := ParseValues(raw)
			if err != nil {
				return fmt.Errorf("private values file %s: %w", env.Private, err)
			}
			maps.Copy(e.Private, private)
		} else if !os.IsNotExist(err) {
			return fmt.Errorf("read private values file %s: %w", env.Private, err)
		}
	}
	return nil
}

// Check validates inputs without changing the running selection.
func (e Engine) Check(ctx context.Context, roots []string) error {
	e.traceCheck()
	e.report("Checking devstack configuration and build tools")
	check := func() error {
		started := time.Now()
		e.report("Loading private values for the selected environment")
		if err := e.LoadPrivate(); err != nil {
			return err
		}
		e.report("Resolving selected components and required dependencies")
		p, err := e.Resolve(ctx, roots)
		if err != nil {
			return err
		}
		e.report(fmt.Sprintf("Resolved %d components in %s", len(p.Components), time.Since(started).Round(time.Millisecond)))
		s, err := e.Status()
		if err != nil {
			return err
		}
		old, err := e.forPlan(ctx, s.Applied, s.Source)
		if err != nil {
			return err
		}
		ownershipStarted := time.Now()
		e.report("Checking selected repositories and deployment ownership")
		if err := e.checkSelectionOwnership(ctx, p, old, s); err != nil {
			return err
		}
		e.report(fmt.Sprintf("Repository and deployment checks completed in %s", time.Since(ownershipStarted).Round(time.Millisecond)))
		preflightStarted := time.Now()
		e.report("Checking Docker, Compose and build tools")
		if err := e.preflight(ctx, p); err != nil {
			return err
		}
		e.report(fmt.Sprintf("Prerequisite checks completed in %s", time.Since(preflightStarted).Round(time.Millisecond)))
		return nil
	}
	if err := check(); err != nil {
		release, lockErr := lock(e.Work)
		if lockErr != nil {
			return errors.Join(err, lockErr)
		}
		defer release()
		s, stateErr := e.Status()
		if stateErr != nil {
			return errors.Join(err, stateErr)
		}
		return e.stateStage(&s, "validate", func() error { return err })
	}
	return nil
}

// RunSetup executes a declared project step using the project's runtime environment.
func (e Engine) RunSetup(ctx context.Context, step Step) error {
	if err := e.LoadPrivate(); err != nil {
		return err
	}
	return e.runStep(ctx, step)
}

func (e Engine) runtimeEnv() map[string]string {
	env := maps.Clone(e.Private)
	if env == nil {
		env = map[string]string{}
	}
	env["GITSI_DEVSTACK_WORKSPACE"] = e.Work
	env["GITSI_DEVSTACK_SOURCE"] = e.Source
	env["GITSI_DEVSTACK_ENV"] = e.Env
	env["GITSI_DEVSTACK_ROUTES"] = filepath.Join(e.Work, "routes")
	return env
}

func (e Engine) compose(ctx context.Context, component Component, args ...string) ([]byte, error) {
	return e.Run(ctx, e.Source, e.runtimeEnv(), nil, append(e.composeArgs(component.Group, false), args...)...)
}

// ValidateValues verifies required inputs for the selected services using Compose's effective values.
func (e Engine) ValidateValues(ctx context.Context, p Plan) error {
	var problems []error
	if e.Manifest.Routing != nil {
		if _, err := e.routeConfig(p); err != nil {
			problems = append(problems, err)
		}
	}
	type serviceValues struct {
		Environment map[string]*string
	}
	type groupResult struct {
		model struct {
			Services map[string]serviceValues
		}
		runErr, decodeErr error
	}
	values := map[string]map[string]string{}
	selected := map[string][]string{}
	for _, item := range p.Components {
		if item.Compose != "" {
			c := e.Manifest.Components[item.Name]
			selected[c.Group] = append(selected[c.Group], c.Service)
		}
	}
	config := func(c Component, services []string) groupResult {
		out, err := e.compose(ctx, c, append([]string{"config", "--format", "json"}, services...)...)
		result := groupResult{runErr: err}
		if err == nil {
			result.decodeErr = json.Unmarshal(out, &result.model)
			if p.effectiveGroups != nil && len(services) == len(selected[c.Group]) {
				p.effectiveGroups[c.Group] = e.readEffectiveGroup(out)
			}
		}
		return result
	}
	groups := map[string]groupResult{}
	for _, item := range p.Components {
		if item.Compose == "" {
			continue
		}
		c := e.Manifest.Components[item.Name]
		sources := strings.Join(item.Values, ", ")
		result, ok := groups[c.Group]
		if !ok {
			result = config(c, selected[c.Group])
			groups[c.Group] = result
		}
		if result.runErr != nil && len(selected[c.Group]) > 1 {
			// Preserve the component-specific error on invalid configurations.
			result = config(c, []string{c.Service})
		}
		if result.runErr != nil {
			problems = append(problems, componentFailure(item.Name, fmt.Errorf("invalid effective Compose configuration (sources: %s): %w", sources, result.runErr)))
			continue
		}
		keys := slices.Concat(c.Required, e.Manifest.Environments[e.Env].Required[item.Name])
		if len(keys) == 0 {
			continue
		}
		if result.decodeErr != nil {
			problems = append(problems, componentFailure(item.Name, errors.New("cannot read effective Compose variables")))
			continue
		}
		effective := result.model.Services[c.Service].Environment
		for _, key := range keys {
			value := ""
			if entry, defined := effective[key]; defined {
				if entry != nil {
					value = *entry
				}
			} else {
				group, ok := values[c.Group]
				if !ok {
					var err error
					group, err = e.composeEnvironment(ctx, c)
					if err != nil {
						problems = append(problems, componentFailure(item.Name, fmt.Errorf("could not resolve Compose values (sources: %s): %w", sources, err)))
						break
					}
					values[c.Group] = group
				}
				value = group[key]
			}
			if strings.TrimSpace(value) == "" {
				problems = append(problems, componentFailure(item.Name, keyError(key, "required variable %s is missing (sources: %s)", key, sources)))
			}
		}
	}
	return errors.Join(problems...)
}

func (e Engine) composeEnvironment(ctx context.Context, c Component) (map[string]string, error) {
	out, err := e.compose(ctx, c, "config", "--environment")
	if err != nil {
		return nil, err
	}
	values := map[string]string{}
	for line := range strings.SplitSeq(string(out), "\n") {
		if key, value, ok := strings.Cut(strings.TrimSuffix(line, "\r"), "="); ok {
			values[key] = value
		}
	}
	return values, nil
}

func (e Engine) preflight(ctx context.Context, p Plan) error {
	needsDocker := slices.ContainsFunc(p.Components, func(item Planned) bool { return item.Compose != "" })
	if needsDocker {
		if _, err := e.Run(ctx, e.Source, nil, nil, append(e.docker(), "version", "--format", "{{.Server.Version}}")...); err != nil {
			return fmt.Errorf("docker engine is unavailable: %w", err)
		}
		if _, err := e.Run(ctx, e.Source, nil, nil, append(e.docker(), "compose", "version")...); err != nil {
			return fmt.Errorf("docker compose is unavailable: %w", err)
		}
	}
	if err := e.validateTools(ctx, p); err != nil {
		return err
	}
	return e.ValidateValues(ctx, p)
}

func (e Engine) validateTools(ctx context.Context, p Plan) error {
	tools := map[string]string{}
	if len(p.Revisions) > 0 {
		tools["git"] = "repositories"
	}
	for _, step := range e.Manifest.Setup {
		for _, tool := range step.Tools {
			tools[tool] = "project setup"
		}
	}
	for _, item := range p.Components {
		if b := e.Manifest.Components[item.Name].Build; b != nil && item.Compose != "" {
			for _, tool := range b.Tools {
				tools[tool] = item.Name
			}
		}
	}
	var problems []error
	for _, tool := range sortedKeys(tools) {
		if _, err := exec.LookPath(tool); err != nil {
			problems = append(problems, fmt.Errorf("%s: %s", tools[tool], missingTool(tool, filepath.SplitList(os.Getenv("PATH")), exec.LookPath)))
		}
	}
	jdks := map[string]string{}
	for _, item := range p.Components {
		if b := e.Manifest.Components[item.Name].Build; b != nil && b.Maven != nil && item.Compose != "" {
			jdks[b.Maven.Java] = item.Name
		}
	}
	for _, version := range sortedKeys(jdks) {
		if problem := jdkProblem(version, e.runtimeEnv(), javaStarts); problem != "" {
			problems = append(problems, fmt.Errorf("%s: %s", jdks[version], problem))
		} else if mvn, err := exec.LookPath("mvn"); err == nil && tools["mvn"] != "" {
			// finding it is not enough: an installation can have parts this session cannot read
			env := e.runtimeEnv()
			key := toolCheckKey(mvn, version, env)
			if _, known := e.toolChecks()[key]; known {
				continue
			}
			if _, err := e.Run(ctx, e.Source, env, nil, mavenCommand(MavenImage{Java: version}, env, "-v")...); err != nil {
				problems = append(problems, fmt.Errorf("%s: %s", jdks[version], brokenTool("mvn", mvn, err)))
			} else {
				e.rememberTool(key)
			}
		}
	}
	return errors.Join(problems...)
}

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

// Apply deploys a plan and records both the last applied selection and any failed stage.
func (e Engine) Apply(ctx context.Context, roots []string, exact bool) (s State, err error) {
	e.traceApply()
	release, err := lock(e.Work)
	if err != nil {
		return State{}, err
	}
	defer release()
	s, err = e.Status()
	if err != nil {
		return s, err
	}
	s.retry = s.KeptFor(e.Env)
	if !s.retry {
		if err := e.recover(ctx, &s); err != nil {
			return s, err
		}
	}
	resolveStarted := time.Now()
	e.report("Resolving the devstack selection")
	before := s
	previousPending, previousSource := before.legacyPending()
	old, err := e.forPlan(ctx, s.Applied, s.Source)
	if err != nil {
		return s, err
	}
	if !exact {
		roots = s.Roots(e.Env, roots)
	}
	p, err := e.Resolve(ctx, roots)
	if err != nil {
		resolveErr := err
		err = e.stateStage(&s, "plan", func() error { return resolveErr })
		return s, err
	}
	if len(roots) > 0 && e.resume(ctx, &p, old, &s, resolveStarted) {
		return s, nil
	}
	s.Pending, s.PendingSource, s.Restoration = &p, e.Source, ""
	p.effectiveGroups = map[string]effectiveGroup{}
	if err := e.stateStage(&s, "validate", func() error { return e.validate(ctx, &p, roots, old, before) }); err != nil {
		return s, err
	}
	p.fingerprint = e.deployedFingerprint(ctx, &p)
	changed := e.changed(ctx, p, &s)
	for _, message := range e.outsideHosts(p) {
		e.report("Warning: " + message)
	}
	e.reportElapsed("Resolve", resolveStarted)
	s.Kept = false // from here on this is an ordinary transaction again: it rolls back unless it is kept once more
	defer e.rollbackOnError(ctx, &s, &err)
	p.buildInputs = map[string]string{}
	if err := e.stateStage(&s, "record previous selection", func() error {
		if s.retry {
			return e.continueKept(ctx, old, &s)
		}
		if s.Applied == nil {
			return e.begin(ctx, old, &s)
		}
		affected := slices.DeleteFunc(slices.Clone(s.Applied.Components), func(item Planned) bool { return !changed(item.Name) })
		return e.begin(ctx, old, &s, affected...)
	}); err != nil {
		return s, err
	}
	if err := e.stateStage(&s, "build", func() error { return e.build(ctx, p, &s) }); err != nil {
		return s, err
	}
	applyStarted := time.Now()
	defer func() { e.reportElapsed("Apply", applyStarted) }()
	if err := e.stateStage(&s, "prepare", func() error { return e.prepare(ctx, &p, roots, old, &s) }); err != nil {
		return s, err
	}
	return s, e.rollout(ctx, &p, old, previousPending, previousSource, &s, changed)
}

func (s State) legacyPending() (*Plan, string) {
	if s.Restoration == "" && (s.Stage == "infrastructure and jobs" || s.Stage == "routes" ||
		s.Stage == "services" || s.Stage == "stop retired services" || s.Stage == "stop") {
		return s.Pending, s.PendingSource
	}
	return nil, ""
}

func (e Engine) commitSelection(ctx context.Context, s *State, next *Plan, effective string) error {
	return e.stateStage(s, "record applied selection", func() error {
		return e.recordSelection(ctx, s, next, effective)
	})
}

func (e Engine) recordSelection(ctx context.Context, s *State, next *Plan, effective string) error {
	prior := *s
	history, err := e.recordDeployments(ctx, prior, next, effective)
	if err != nil {
		return err
	}
	s.Applied, s.Pending, s.Source, s.Fingerprint, s.FingerprintParts = next, nil, e.Source, "", nil
	if next != nil {
		s.FingerprintParts = next.fingerprintParts
		s.Fingerprint = next.fingerprint // empty for deployments that are not a plain up (debug, stop): no fast path after them
	}
	s.Stage, s.Failure, s.Component, s.PendingSource, s.Restoration = "", "", "", "", ""
	s.effective, s.change, s.Kept = effective, nil, false
	s.previous = history
	if next != nil && len(s.stopped) > 0 {
		s.stopped = maps.Clone(s.stopped)
		for _, item := range next.Components {
			delete(s.stopped, e.identity(item))
		}
	}
	s.mirrorSeen, s.MirrorNotices = retainWorktreeRefs(next, s.mirrorSeen), retainWorktreeRefs(next, s.MirrorNotices)
	if prior.Applied != nil && next != nil {
		for _, item := range prior.Applied.Components {
			if item.Repo == "" || prior.Applied.ServiceSource(item).Hold {
				continue
			}
			for _, candidate := range next.Components {
				if candidate.Name == item.Name && candidate.Repo == item.Repo && next.ServiceSource(candidate).Hold {
					old := prior.Applied.ServiceSource(item)
					if old.Branch == e.Manifest.Repositories[item.Repo].Branch {
						s.mirrorSeen[item.Repo] = MirrorRef{Branch: old.Branch, Commit: old.Commit}
					}
				}
			}
		}
	}
	if next != nil {
		for name, ref := range retainWorktreeRefs(next, next.worktreeRefs) {
			if _, seen := s.mirrorSeen[name]; !seen {
				s.mirrorSeen[name] = ref
			}
		}
	}
	if err := e.save(s); err != nil {
		*s = prior
		return err
	}
	e.releaseDeployments(ctx, prior, *s)
	e.releaseTransitionImages(ctx, prior.change, s.previous)
	e.prune(ctx, *s)
	return nil
}

// jobKey identifies what a job runs with: its environment, its definition with the values in it, and its image's build.
func (e Engine) jobKey(service map[string]json.RawMessage, item Planned, s *State) string {
	service = maps.Clone(service)
	delete(service, "build") // it names the project's folder
	return fingerprint([]any{e.Env, service, s.Builds[item.Name]})
}

func (e Engine) start(ctx context.Context, item Planned, s *State, preserve bool, effective string) error {
	c := e.Manifest.Components[item.Name]
	ctx, cancel := context.WithTimeout(ctx, 12*time.Minute)
	defer cancel()
	compose := func(args ...string) ([]byte, error) {
		if effective != "" {
			return e.composeEffective(ctx, c, effective, args...)
		}
		return e.compose(ctx, c, args...)
	}
	if item.Kind == "job" {
		model, err := e.readServiceModel(c, effective)
		if err != nil {
			return componentFailure(item.Name, err)
		}
		service, err := model.service(c.Service)
		if err != nil {
			return componentFailure(item.Name, err)
		}
		key := e.jobKey(service, item, s)
		if s.Jobs[item.Name] == key {
			return nil
		}
		e.report("Running initialization job " + item.Name)
		if _, err := compose("run", "--rm", "--no-deps", "-T", c.Service); err != nil {
			return componentFailure(item.Name, fmt.Errorf("initialization job failed: %w", err))
		}
		s.Jobs[item.Name] = key
		return e.save(s)
	}
	args := []string{"up", "-d", "--no-deps", "--no-build", "--wait", "--wait-timeout", "600"}
	if preserve {
		args = append(args, "--no-recreate")
	}
	e.report("Starting " + item.Name + " and checking health")
	if _, err := compose(append(args, c.Service)...); err != nil {
		return componentFailure(item.Name, fmt.Errorf("service failed to start or become healthy: %w%s", err, e.serviceLogs(compose, item.Name, c.Service)))
	}
	if s.Pending != nil {
		if port := s.Pending.Services[item.Name].DebugPort; port != 0 {
			address := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
			// Ask Compose for this service's own mapping: the address is announced only if its container publishes it.
			out, err := compose("port", c.Service, strconv.Itoa(jdwpPort))
			if published := strings.Fields(string(out)); err != nil || !slices.Contains(published, address) {
				seen := "nothing"
				if len(published) > 0 {
					seen = fmt.Sprintf("%q", strings.Join(published, " "))
				}
				return componentFailure(item.Name, fmt.Errorf("the JVM debugger was not announced on %s: Compose service %s publishes its port %d on %s; check that service's ports in its Compose files",
					address, c.Service, jdwpPort, seen))
			}
		}
	}
	return nil
}

func (e Engine) stopServices(ctx context.Context, prior Plan, next Engine, keep *Plan, s *State, touched map[string]bool, effective string) error {
	if effective == "" {
		if err := e.LoadPrivate(); err != nil {
			return err
		}
	}
	keepServices := map[string]bool{}
	if keep != nil {
		for _, item := range keep.Components {
			if item.Compose != "" {
				keepServices[next.identity(item)] = true
			}
		}
	}
	for i := len(prior.Components) - 1; i >= 0; i-- {
		item := prior.Components[i]
		if item.Compose == "" || item.Kind == "job" {
			continue
		}
		id := e.identity(item)
		if keepServices[id] || touched != nil && !touched[id] {
			continue
		}
		c, ok := e.Manifest.Components[item.Name]
		if !ok {
			return componentFailure(item.Name, errors.New("required to stop previously applied service"))
		}
		if s != nil && touched == nil {
			if err := e.touch(s, item); err != nil {
				return err
			}
		}
		var err error
		e.report("Stopping " + item.Name)
		if effective != "" {
			_, err = e.composeEffective(ctx, c, effective, "stop", c.Service)
		} else {
			_, err = e.compose(ctx, c, "stop", c.Service)
		}
		if err != nil {
			return componentFailure(item.Name, fmt.Errorf("stop: %w", err))
		}
		if s != nil {
			if err := e.recordStoppedContainers(ctx, id, s); err != nil {
				return componentFailure(item.Name, err)
			}
		}
	}
	return nil
}
