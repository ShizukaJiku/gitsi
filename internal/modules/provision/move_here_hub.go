package provision

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/devstack"
	"github.com/ShizukaJiku/gitsi/internal/fault"
	"github.com/ShizukaJiku/gitsi/internal/fsx"
	"github.com/ShizukaJiku/gitsi/internal/hubop"
	"github.com/ShizukaJiku/gitsi/internal/ident"
	"github.com/ShizukaJiku/gitsi/internal/layout"
	"github.com/ShizukaJiku/gitsi/internal/machines"
	"github.com/ShizukaJiku/gitsi/internal/module"
	"github.com/ShizukaJiku/gitsi/internal/policy"
	"github.com/ShizukaJiku/gitsi/internal/procx"
	"github.com/ShizukaJiku/gitsi/internal/transport"
	"github.com/ShizukaJiku/gitsi/internal/version"
	"github.com/ShizukaJiku/gitsi/internal/watch"
)

// The hub's side of `gitsi move here`. The work is done by a process of its own (moveWorker), which outlives the session that asked
// for it: closing the SSH server ends every session.

const (
	moveStartOp    = "setup.move-start"
	moveProgressOp = "setup.move-progress"

	moveRunning = "running"
	moveFailed  = "failed"
	moveLeaving = "leaving" // it ceded, or is about to: leave.go
)

type moveStart struct {
	Check bool             `json:"check,omitempty"` // only check, and say what there is to do
	ID    string           `json:"id"`              // the machine that asks to be the hub
	You   machines.Reserve `json:"you"`             // how that machine reaches this one
	Term  int              `json:"term,omitempty"`  // the last change of hub it knows
}

type movePlan struct {
	Repos    int      `json:"repos"` // to copy
	Projects int      `json:"projects"`
	Files    int      `json:"files"`
	Missing  []string `json:"missing,omitempty"` // what the projects need to build and that machine lacks
	Images   int      `json:"images,omitempty"`  // of the stacks, to copy
	// Stacks run on the hub: they stop there and start on the other machine, with the memory its Docker has.
	Stacks    []devstack.Stack `json:"stacks,omitempty"`
	Memory    int64            `json:"memory,omitempty"`
	HubMemory int64            `json:"hub_memory,omitempty"`
	ClipAuto  bool             `json:"clip_auto,omitempty"` // the hub sends every copy
}

// moveProgress is ~/.gitsi/move.json on the hub: the last move, and how it goes.
type moveProgress struct {
	State string           `json:"state"`
	Step  string           `json:"step,omitempty"`
	Error string           `json:"error,omitempty"`
	To    machines.Machine `json:"to"`
	You   machines.Reserve `json:"you"`
	Term  int              `json:"term,omitempty"` // moveStart.Term; once this machine cedes, the other one's
	// From just before this machine cedes: the folders that still have the hub's names, how what is set aside of them ends, and where
	// the other one has its repos (leave.go).
	Left  []string `json:"left,omitempty"`
	Aside string   `json:"aside,omitempty"`
	Repos string   `json:"repos,omitempty"`
}

func moveRecord() (string, error) {
	cfg, err := config.Path()
	return filepath.Join(filepath.Dir(cfg), "move.json"), err
}

func (p moveProgress) save() error {
	file, err := moveRecord()
	if err != nil {
		return err
	}
	b, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return err
	}
	return fsx.WriteFileAtomic(file, b, 0o600)
}

func readMove() (p moveProgress, running bool, err error) {
	file, err := moveRecord()
	if err != nil {
		return p, false, err
	}
	release, err := fsx.Lock(file+".lock", 0) // the worker holds it while it lives
	if running = errors.Is(err, fsx.ErrLocked); err == nil {
		release()
	} else if !running {
		return p, false, err
	}
	p, err = readMoveFile(file)
	return p, running, err
}

func readMoveFile(file string) (p moveProgress, err error) {
	b, err := fsx.ReadFileRetry(file)
	if errors.Is(err, os.ErrNotExist) {
		return p, nil
	}
	if err != nil {
		return p, err
	}
	return p, json.Unmarshal(b, &p)
}

func endedBefore(step string) string {
	return "the process that was moving it ended before handing over (" + step + "). What it printed is on the hub, in .gitsi/move.log, until the next try"
}

func hubMoveProgress(context.Context, *module.Env, json.RawMessage, func(hubop.Event)) (any, error) {
	p, running, err := readMove()
	if err != nil {
		return nil, err
	}
	if !running && (p.State == moveRunning || p.State == moveLeaving) {
		p.State, p.Error = moveFailed, endedBefore(p.Step)
	}
	return p, nil
}

// Variables for tests.
var (
	moveIsAdmin   = IsAdmin
	moveDial      = dialNewHub
	startMoveWork = func() error {
		self, err := os.Executable()
		if err != nil {
			return err
		}
		file, err := moveRecord()
		if err != nil {
			return err
		}
		log, err := os.OpenFile(strings.TrimSuffix(file, ".json")+".log", os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
		if err != nil {
			return err
		}
		defer log.Close()
		worker := procx.Outlive(exec.Command(self, "__move"))
		worker.Stdout, worker.Stderr = log, log
		if err := worker.Start(); err != nil {
			return err
		}
		return worker.Process.Release()
	}
)

func hubMoveStart(ctx context.Context, env *module.Env, raw json.RawMessage, _ func(hubop.Event)) (any, error) {
	var a moveStart
	if err := hubop.Args(raw, &a); err != nil {
		return nil, err
	}
	if err := a.You.Valid(); err != nil {
		return nil, &hubop.Error{Code: hubop.CodeInvalid, Message: err.Error()}
	}
	if _, running, err := readMove(); err != nil || running {
		return nil, errors.Join(err, errors.New("the hub is already moving to another machine"))
	}
	list, err := machines.Of(env.Config).Reserves("")
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(list, func(m machines.Machine) bool { return m.ID == a.ID })
	if i < 0 {
		return nil, errors.New("the hub does not know that machine as a possible hub. There, as Administrator: gitsi setup hub -reserve")
	}
	w, err := newMove(env, moveProgress{State: moveRunning, Step: "starting", To: list[i], You: a.You, Term: a.Term})
	if err != nil {
		return nil, err
	}
	if err := w.ready(ctx); err != nil {
		return nil, err
	}
	if a.Check {
		return w.plan(ctx)
	}
	if err := w.p.save(); err != nil {
		return nil, err
	}
	if err := startMoveWork(); err != nil {
		return nil, err
	}
	for range 100 { // until it holds its lock: before that, asking how it goes would say that it ended
		if p, running, err := readMove(); err == nil && (running || p.State != moveRunning) {
			return movePlan{}, nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	return nil, errors.New("the process that moves the hub did not start")
}

// hubMove is one move, on the hub.
type hubMove struct {
	env *module.Env
	hub *newHub
	sys System // only to close the SSH server
	lay layout.Layout
	p   moveProgress
}

func newMove(env *module.Env, p moveProgress) (*hubMove, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	sys, err := hubMachine()
	return &hubMove{env: env, sys: sys, lay: layout.ForHub(env.Config, home), p: p}, err
}

// busy says what still runs on this hub and would lose its files.
func (w *hubMove) busy(ctx context.Context) error {
	var problems []string
	root := devstack.Root(w.lay.Home)
	projects, _ := os.ReadDir(root)
	for _, p := range projects {
		if !p.IsDir() {
			continue
		}
		release, err := devstack.LockProject(filepath.Join(root, p.Name()))
		if err != nil {
			problems = append(problems, err.Error())
			continue
		}
		release()
	}
	running, _ := filepath.Glob(filepath.Join(filepath.FromSlash(w.lay.Jobs), "*", "running"))
	for _, file := range running { // a job holds this lock while it runs
		release, err := fsx.Lock(file, 0)
		if errors.Is(err, fsx.ErrLocked) {
			problems = append(problems, "job "+filepath.Base(filepath.Dir(file))+" is still running")
		} else if err == nil {
			release()
		}
	}
	if len(problems) > 0 {
		return fmt.Errorf("this hub is in use, so nothing was changed:\n  %s", strings.Join(problems, "\n  "))
	}
	return nil
}

// ready says why the hub cannot move now.
func (w *hubMove) ready(ctx context.Context) error {
	if !moveIsAdmin() {
		return errors.New("the hub's user is not an administrator in its ssh sessions, and closing the SSH server needs it")
	}
	list, err := machines.Of(w.env.Config).List()
	if err != nil {
		return err
	}
	var old []string
	for _, e := range w.env.Config.Edges {
		if !ident.Valid(e.Name) {
			continue // a key without its machine's name, as `gitsi setup key` leaves: whose it is, nobody knows
		}
		if _, seen := machines.Find(list, e.Name); !seen {
			old = append(old, e.Name)
		}
	}
	if len(old) > 0 {
		return fmt.Errorf("these edges have not shown a gitsi that can follow the hub: %s. Update them and run there 'gitsi machines'; one that is no longer used: gitsi setup hub rm <name>", strings.Join(old, ", "))
	}
	if err := w.busy(ctx); err != nil {
		return err
	}
	out, err := w.sys.PowerShell(ctx, sshSessions+listCommands)
	if err != nil {
		return fmt.Errorf("could not see what is running on the hub: %w", err)
	}
	var running []string
	for line := range strings.Lines(out) {
		if line = strings.TrimSpace(line); line != "" {
			running = append(running, watch.Printable(line, 120))
		}
	}
	if len(running) > 0 {
		return fmt.Errorf("the hub is in use: these commands would be cut (gitsi run, gitsi connect, docker):\n  %s", strings.Join(running, "\n  "))
	}
	return nil
}

// dial logs in to the machine that will be the hub.
func (w *hubMove) dial(ctx context.Context) error {
	quiet := *w.env
	quiet.Stdout = quiet.Stderr // stdout carries the answer of an operation
	r := w.p.To.Reserve
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	// its address may be another machine's by now, and what is copied has private values
	if _, err := VerifyHostKey(ctx, hostScanner, r.Host, r.Port, r.HostKey, filepath.Join(home, ".ssh", "known_hosts")); err != nil {
		if fe, ok := fault.As(err); ok && fe.Kind == fault.HostKey {
			err = fmt.Errorf("%s. If that machine was reinstalled, on the hub: ssh-keygen -R %s. Then there, as Administrator: gitsi setup hub -reserve", fe.Msg, transport.HostKeyName(r.Host, r.Port))
		}
		return fmt.Errorf("%s was not reached at %s: %w", w.p.To.Label(), r.Host, err)
	}
	hub, err := moveDial(ctx, &quiet, r.Host, r.User, r.Port, w.env.Config.Hub.KeyFile, false)
	if err != nil {
		return fmt.Errorf("the hub cannot log in to %s at %s: %w", w.p.To.Label(), r.Host, err)
	}
	hub.reserve = true
	w.hub = hub
	w.p.Repos = hub.lay.Repos
	return nil
}

func (w *hubMove) plan(ctx context.Context) (movePlan, error) {
	if err := w.dial(ctx); err != nil {
		return movePlan{}, err
	}
	h, st, err := w.compare(ctx, false)
	if err != nil {
		return movePlan{}, err
	}
	todo := h.missingIn(st)
	if err := errors.Join(h.fits(todo), w.mailFits()); err != nil {
		return movePlan{}, err
	}
	plan := movePlan{Repos: len(todo.repos), Projects: len(todo.projects), Files: len(todo.files), Missing: st.Missing, ClipAuto: w.env.Config.Clip.Auto}
	stacks, names, err := w.stacks(ctx)
	if err != nil || len(stacks)+len(names) == 0 {
		return plan, err
	}
	lack, _, there, err := w.lackingImages(ctx, names)
	if err != nil {
		return movePlan{}, err
	}
	if !there.Engine {
		return movePlan{}, errNoDocker
	}
	plan.Images, plan.Stacks, plan.Memory = len(lack), stacks, there.Memory
	plan.HubMemory, _ = engineMemory(ctx)
	return plan, nil
}

// compare reads what this hub holds and what the other machine has of it. The last copy also takes the mailbox.
func (w *hubMove) compare(ctx context.Context, last bool) (h holdings, st hubState, err error) {
	if h, err = readHoldings(ctx, w.env, w.hub.lay.Home); err != nil {
		return h, st, err
	}
	if last {
		if err := w.addMail(&h); err != nil {
			return h, st, err
		}
	}
	from := filepath.Join(filepath.FromSlash(h.lay.Home), filepath.FromSlash(registerFile))
	sum, size, err := fileSum(from)
	if err != nil {
		return h, st, err
	}
	h.files[registerFile] = movedFile{path: from, sum: sum, size: size}
	st, err = w.theirs(ctx, h)
	return h, st, err
}

func (w *hubMove) theirs(ctx context.Context, h holdings) (st hubState, err error) {
	q := h.query()
	if q.Me, err = machines.LocalID(); err != nil {
		return st, err
	}
	if err = w.hub.call(ctx, w.env, moveStateOp, q, &st); err != nil {
		return st, err
	}
	w.hub.repos = st.ReposDir
	known, err := machines.KnownMandate()
	w.hub.term = max(known.Term, w.p.Term) // it knows a later one when this hub was paired by hand, and it is the one that asked
	if err == nil && !st.Hub && st.Term > w.hub.term {
		err = fmt.Errorf("%s knows a later change of hub (number %d; this one knows %d), so nothing is copied over what it has. If this machine is the hub, there: gitsi setup edge", w.p.To.Label(), st.Term, known.Term)
	}
	return st, err
}

// extra is what the copy holds and this hub no longer does, which would come back to life there, and the refs a push will replace.
func (h holdings) extra(st hubState) (a readyArgs) {
	a.Unref, a.Replace = map[string]map[string]string{}, map[string]map[string]string{}
	for name, refs := range st.Repos {
		ours, known := h.repos[name]
		if !known {
			a.Drop = append(a.Drop, name)
			continue
		}
		stale, old := map[string]string{}, map[string]string{}
		for ref, commit := range refs {
			if ours[ref] == "" {
				stale[ref] = commit
			} else if ours[ref] != commit && !strings.HasPrefix(ref, "refs/gitsi/") { // mirrors of the origin: it has them
				old[ref] = commit
			}
		}
		if len(old) > 0 {
			a.Replace[name] = old
		}
		if len(stale) > 0 {
			a.Unref[name] = stale
		}
	}
	for name := range st.Projects {
		if !slices.ContainsFunc(h.projects, func(m devstack.Movable) bool { return m.Name == name }) {
			a.Projects = append(a.Projects, name)
		}
	}
	a.Files = st.Stale
	return a
}

func (w *hubMove) askReady(ctx context.Context, a readyArgs) error {
	a.Term = w.hub.term
	return w.hub.call(ctx, w.env, moveReadyOp, a, nil)
}

// copy leaves on the other machine the same this hub holds: also without the branches, hosts and projects it no longer has.
func (w *hubMove) copy(ctx context.Context, last bool) error {
	h, st, err := w.compare(ctx, last)
	if err != nil {
		return err
	}
	if len(st.Repos) > 0 && !exists(filepath.FromSlash(h.lay.Repos)) { // a disk that is not there is not a hub without repos
		return fmt.Errorf("the folder of the repos is missing (%s), so the copy was left as it was. If the hub has none, create the folder empty", h.lay.Repos)
	}
	if err := w.askReady(ctx, h.extra(st)); err != nil {
		return err
	}
	if st, err = w.theirs(ctx, h); err != nil {
		return err
	}
	todo := h.missingIn(st)
	if err := h.fits(todo); err != nil {
		return err
	}
	failed := pushRepos(ctx, w.env, w.hub, h, slices.Concat(todo.repos, todo.mirrors))
	if ctx.Err() != nil {
		return ctx.Err()
	}
	settings := st.Mailbox != w.env.Config.Mailbox || !slices.Equal(slices.Sorted(slices.Values(st.Hosts)), slices.Sorted(slices.Values(h.hosts)))
	if settings || len(todo.projects)+len(todo.files) > 0 {
		if _, err := sendFiles(ctx, w.env, w.hub, h, todo); err != nil {
			return err
		}
	}
	h, after, err := w.compare(ctx, last) // read again: the hub may be in use
	if err != nil {
		return err
	}
	left := h.missingIn(after)
	if again := slices.Concat(left.repos, left.mirrors); len(again) > 0 {
		if err := w.askReady(ctx, h.extra(after)); err != nil {
			return err
		}
		failed = pushRepos(ctx, w.env, w.hub, h, again)
		if after, err = w.theirs(ctx, h); err != nil {
			return err
		}
		left = h.missingIn(after)
	}
	if problems := left.problems(failed, after); len(problems) > 0 {
		return fmt.Errorf("the copy is not complete:\n  %s", strings.Join(problems, "\n  "))
	}
	me, err := thisMachine()
	if err != nil {
		return err
	}
	return w.askReady(ctx, readyArgs{Done: &me, Deployed: w.deployed(h)})
}

// deployed is what runs, or ran last, of each project, whose commits the other machine keeps when it is the hub.
func (w *hubMove) deployed(h holdings) map[string]*devstack.Plan {
	all := map[string]*devstack.Plan{}
	for _, p := range h.projects {
		plan, err := devstack.AppliedPlan(filepath.Join(devstack.Root(h.lay.Home), p.Name))
		if err != nil { // the copy is worth more than this
			w.tell("the commits deployed of "+p.Name, err)
		} else if plan != nil {
			all[p.Name] = plan
		}
	}
	return all
}

// sshSessions leaves in $in every process an ssh session started, and in $servers the server's own.
const sshSessions = `$ErrorActionPreference = 'Stop'
function Get-Session {
  $all = @(Get-CimInstance Win32_Process)
  $script:servers = @($all | Where-Object { $_.Name -in 'sshd.exe','sshd-session.exe','sshd-auth.exe' })
  $script:in = @()
  $level = $script:servers
  while ($level) {
    $level = @(foreach ($p in $level) { $all | Where-Object { $_.ParentProcessId -eq $p.ProcessId -and $_.CreationDate -ge $p.CreationDate -and $_.Name -notin 'sshd.exe','sshd-session.exe','sshd-auth.exe' } })
    $script:in += $level
  }
}
Get-Session
`

// listCommands prints what the sessions run, one per line. What gitsi itself asks for (gitsi.exe serve --stdio, gitsi.exe __...)
// answers at once or tries again; a command of the user's may name gitsi too, as every `gitsi run -repo` does. This very script
// runs in the session that asks for the move.
const listCommands = `$script:in | Where-Object { $_.ProcessId -ne $PID -and $_.Name -in 'powershell.exe','pwsh.exe','cmd.exe' -and $_.CommandLine -notmatch 'gitsi(\.exe)?[''")]*\s+(serve --stdio|__\w)' } |
  ForEach-Object { ([string]$_.CommandLine) -replace '\s+', ' ' }`

// closeForMove stops the SSH server and ends the sessions it has, with what they run. Its start with Windows is not changed, so a
// restart opens it again; and so does another process, when the worker ends for whatever reason or takes too long.
func closeForMove(worker int) string {
	return sshSessions + fmt.Sprintf(`Start-Process powershell.exe -WindowStyle Hidden -ArgumentList '-NoProfile','-NonInteractive','-Command',"Wait-Process -Id %d -Timeout %d -ErrorAction SilentlyContinue; Start-Service sshd"
Stop-Service sshd -Force
$before = $script:in + $script:servers
Get-Session
$before + $script:in + $script:servers | Where-Object { $_.ProcessId -ne %d } | Sort-Object ProcessId -Unique |
  ForEach-Object { Stop-Process -Id $_.ProcessId -Force -ErrorAction SilentlyContinue }`, worker, int(maxClosed.Seconds()), worker)
}

const reopenSSH = "$ErrorActionPreference = 'Stop'\nStart-Service sshd"

// maxClosed bounds how long the hub stays closed, and lastCopy how long the copy made meanwhile may take.
const (
	maxClosed = 15 * time.Minute
	lastCopy  = 10 * time.Minute
)

// moveWorker is `gitsi __move`: it does the move move.json describes.
func moveWorker(ctx context.Context, env *module.Env, args []string) error {
	if len(args) != 0 || env.Config.Role != config.RoleHub {
		return errors.New("gitsi __move is started by the hub itself")
	}
	file, err := moveRecord()
	if err != nil {
		return err
	}
	release, err := fsx.Lock(file+".lock", 5*time.Second) // readMove holds it for a moment, and hubMoveStart calls it until this one has it
	if err != nil {
		return err
	}
	defer release()
	p, err := readMoveFile(file)
	if err != nil {
		return err
	}
	if p.State != moveRunning {
		return errors.New("there is no move to do")
	}
	w, err := newMove(env, p)
	if err == nil {
		err = w.run(ctx)
	}
	if err != nil && env.Config.Role == config.RoleHub {
		if w != nil {
			p = w.p
		}
		p.State, p.Error = moveFailed, err.Error()
		if fe, ok := fault.As(err); ok && fe.Hint != "" {
			p.Error += " (" + fe.Hint + ")"
		}
		_ = policy.Audit(env.Config.Policy, "hub.move-failed", err.Error())
		return errors.Join(err, p.save())
	}
	return err
}

func (w *hubMove) step(s string) error {
	w.p.Step = s
	fmt.Fprintf(w.env.Stdout, "%s %s\n", time.Now().Format(time.TimeOnly), s)
	return w.p.save()
}

// run does the move. Until the hub cedes, a failure leaves everything as it was; from then on this machine is not the hub, and what
// fails is only told.
func (w *hubMove) run(ctx context.Context) (err error) {
	if err := w.step("copying, with the hub working"); err != nil {
		return err
	}
	release, err := machines.LockCopies(copyWait)
	if err != nil {
		return fmt.Errorf("the periodic copy to a reserve is in progress: try again in a few minutes: %w", err)
	}
	defer release()
	if err := w.dial(ctx); err != nil {
		return err
	}
	if err := w.firstCopy(ctx); err != nil {
		return err
	}
	if err := w.ready(ctx); err != nil { // it may have taken a while
		return err
	}
	if err := w.mailFits(); err != nil { // more may have arrived
		return err
	}
	if err := w.step("closing the hub for the last copy"); err != nil {
		return err
	}
	defer func() {
		if _, oerr := w.sys.PowerShell(context.WithoutCancel(ctx), reopenSSH); oerr != nil {
			err = errors.Join(err, fmt.Errorf("the SSH server of this machine could not be started: %w", oerr))
		}
	}()
	if _, err := w.sys.PowerShell(ctx, closeForMove(os.Getpid())); err != nil {
		return fmt.Errorf("could not close SSH: %w", err)
	}
	if err := w.busy(ctx); err != nil { // nothing else can start now
		return err
	}
	me, err := thisMachine()
	if err != nil {
		return err
	}
	if err := machines.Of(w.env.Config).SetReserve(me, w.p.You); err != nil { // the register goes there: this machine is a reserve from now on
		return err
	}
	final, cancel := context.WithTimeout(ctx, lastCopy)
	defer cancel()
	if err := w.copy(final, true); err != nil {
		return err
	}
	term, err := w.cede(ctx, me)
	if err != nil {
		return err
	}
	w.after(context.WithoutCancel(ctx), term)
	return nil
}

// firstCopy is what is copied while the hub works.
func (w *hubMove) firstCopy(ctx context.Context) error {
	limited, cancel := context.WithTimeout(ctx, copyLimit)
	defer cancel()
	err := w.copy(limited, false)
	if err == nil {
		err = w.copyImages(limited)
	}
	if err != nil && ctx.Err() == nil && limited.Err() != nil {
		err = fmt.Errorf("the copy took more than %s, so it was stopped; the next try goes on from what it left: %w", copyLimit, err)
	}
	return err
}

func thisMachine() (machines.Machine, error) {
	id, err := machines.LocalID()
	return machines.Machine{ID: id, Name: localName(), Version: version.Version}, err
}

// cede is the moment this machine stops being the hub. It is saved here before the other machine knows, so a cut leaves no hub for
// a while, and never two: asked by the other machine, this one says that it is the hub.
func (w *hubMove) cede(ctx context.Context, me machines.Machine) (term int, err error) {
	known, err := machines.KnownMandate()
	if err != nil {
		return 0, err
	}
	term = max(known.Term, w.p.Term) + 1
	w.p.Term = term
	if err := w.beginLeaving(); err != nil {
		return 0, err
	}
	if _, err := machines.KeepMandate(machines.Mandate{Term: term, Hub: w.p.To}); err != nil {
		return 0, err
	}
	if err := w.demote(ctx, w.p.You.Reserve); err != nil { // still the hub: with a term of its own again
		_, merr := machines.KeepMandate(machines.Mandate{Term: term + 1, Hub: me})
		return 0, errors.Join(err, merr)
	}
	return term, nil
}

// letsIn is whom this machine lets in, for `move here` to find on record when it is to be the hub again: a hub that gitsi 4.x
// prepared recorded nobody.
func (w *hubMove) letsIn(ctx context.Context) ([]admittedEdge, error) {
	res, err := hubReserveAdmitted(ctx, w.env, nil, nil)
	if err != nil {
		return nil, err
	}
	return toAdmit(res.(reserveAdmitted), w.env.Config.Hub, nil)
}

// demote saves that this machine is an edge of the other one, how the others reach it and whom it lets in.
func (w *hubMove) demote(ctx context.Context, you config.Reserve) error {
	edges, err := w.letsIn(ctx)
	w.tell("whom this machine lets in; before it is the hub again, run there gitsi setup hub -reserve", err)
	// the new hub says them too, but it may be lost before this machine asks
	reserves, err := machines.Of(w.env.Config).Reserves("")
	if err == nil {
		_, err = machines.KeepReserves(reserves)
	}
	w.tell("which machines may become the hub; to know them, run: gitsi machines", err)
	return w.env.Config.Update(func(c *config.Config) error {
		c.Role = config.RoleEdge
		changeHub(c, asHub(w.p.To, config.Hub{KeyFile: w.hub.keyFile, PrevKeyFile: c.Hub.PrevKeyFile, Alias: c.Hub.HostAlias(), Pairing: rand.Text()}), w.p.To.Reserve.HostKey)
		if you.Host != "" {
			c.Reserve = you
			for _, e := range edges {
				fp, _ := Fingerprint(e.PublicKey)
				recordEdge(c, e.Name, fp, e.Addresses)
			}
		}
		if c.RemoteName == "" {
			c.RemoteName = "hub"
		}
		return nil
	})
}

// tell notes what failed once this machine is no longer the hub: there is nothing to go back to.
func (w *hubMove) tell(what string, err error) {
	if err != nil {
		fmt.Fprintf(w.env.Stderr, "%s: %v\n", what, err) // stdout may carry the answer of an operation
		_ = policy.Audit(w.env.Config.Policy, "hub.move", what+": "+err.Error())
	}
}

// useHub makes ssh, git and the clones of this machine go to the other one. A later command tries again what fails.
func (w *hubMove) useHub(ctx context.Context, lay layout.Layout) {
	hub := w.env.Config.Hub
	todo := following{Host: hub.Host, From: union(readFollowing().From, localBase(lay.Repos)), To: remoteBase(hub.HostAlias(), w.p.Repos)}
	w.tell("the clones of this machine still go to its own folder", errors.Join(todo.save(), todo.finish(ctx, w.env.Config)))
}

// after leaves the other machine as the hub and this one as its edge and reserve.
func (w *hubMove) after(ctx context.Context, term int) {
	to := w.p.To
	_ = policy.Audit(w.env.Config.Policy, "hub.move", fmt.Sprintf("%s@%s term %d", to.Reserve.User, to.Reserve.Host, term))
	var err error
	for try := range 3 {
		if try > 0 {
			time.Sleep(activateRetry)
		}
		if err = w.hub.call(ctx, w.env, moveActivateOp, activateArgs{Term: term}, nil); err == nil {
			break
		}
	}
	w.tell("the other machine did not confirm that it is the hub; its next command finishes it", err)
	if w.endLeaving(ctx, nil) != nil {
		return // what this machine held may have changed since, so it is no copy
	}
	self, err := machines.LocalID()
	if err == nil { // what it held is the copy now
		err = machines.Of(w.env.Config).KeepCopy(self, func(c *machines.Copy) { *c = machines.Copy{At: time.Now(), From: to, Kept: c.Kept} })
	}
	w.tell("the date of the copy", err)
}

// Variables for tests: the pause between attempts, and how long a move waits for a copy in progress.
var (
	activateRetry = 3 * time.Second
	copyWait      = 5 * time.Minute
)
