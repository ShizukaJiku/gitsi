// Package watchcmd exposes the hub's notices (docs/WATCH.md) and the shared clipboard (docs/CLIP.md): `gitsi watch` on the edge
// (listens to the hub and shares the clipboard, in a terminal or in the tray), `gitsi watch` on the hub (shares its clipboard) and
// `gitsi edges` on both (who listens). The logic lives in internal/watch, internal/clip and internal/desktop; this only wires
// them to ssh, the config and the CLI.
package watchcmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/clip"
	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/desktop"
	"github.com/ShizukaJiku/gitsi/internal/fault"
	"github.com/ShizukaJiku/gitsi/internal/hub"
	"github.com/ShizukaJiku/gitsi/internal/hubop"
	"github.com/ShizukaJiku/gitsi/internal/install"
	"github.com/ShizukaJiku/gitsi/internal/layout"
	"github.com/ShizukaJiku/gitsi/internal/machines"
	"github.com/ShizukaJiku/gitsi/internal/mailbox"
	"github.com/ShizukaJiku/gitsi/internal/module"
	"github.com/ShizukaJiku/gitsi/internal/procx"
	"github.com/ShizukaJiku/gitsi/internal/progress"
	"github.com/ShizukaJiku/gitsi/internal/proto"
	"github.com/ShizukaJiku/gitsi/internal/transport"
	"github.com/ShizukaJiku/gitsi/internal/version"
	"github.com/ShizukaJiku/gitsi/internal/watch"
)

type mod struct{}

// New returns the module.
func New() module.Module { return mod{} }

func (mod) Name() string { return "watch" }

func (mod) Commands() []module.Command {
	return []module.Command{
		{Name: "watch", Summary: "Hub notices and the shared clipboard, in a terminal or the tray", Roles: module.Both, NeedsHub: true,
			Run: watchCmd, Flags: []string{"-autostart", "-tray"}},
		{Name: "edges", JSON: true, Summary: "The hub's edges and whether they are connected (gitsi watch)", Roles: module.Both, NeedsHub: true, Run: edgesCmd,
			Hidden: true}, // machines lists them too; this one adds their reactions and last heartbeat
	}
}

// HubOps is what an edge asks to list the others.
func (mod) HubOps() []module.HubOp {
	return []module.HubOp{{Name: "watch.edges", Quick: true, Run: func(_ context.Context, env *module.Env, _ json.RawMessage, _ func(hubop.Event)) (any, error) {
		return edgeRows(env.Config)
	}}}
}

// staleAfter: an edge without a heartbeat for longer than this shows as disconnected (the hub beats every 30 s).
const staleAfter = 90 * time.Second

// HubHandler is used by `serve --stdio` on the hub: it watches THIS hub's state (its layout, never one an edge claims). The
// clipboard is always offered; whether the hub's clip policy allows it is checked live, so turning it on or off applies to the
// sessions already open.
func HubHandler(env *module.Env) (hub.Router, []string) {
	home, _ := os.UserHomeDir()
	lay := layout.ForHub(env.Config, home)
	return &watch.Handler{
		Source: &watch.FSSource{
			BinaryPath: filepath.FromSlash(lay.Binary),
			Mailbox:    &mailbox.Store{Root: filepath.FromSlash(lay.Mailbox)},
			JobsDir:    filepath.FromSlash(lay.Jobs),
			ReposDir:   filepath.FromSlash(lay.Repos),
		},
		StateDir:   stateDir(env.Config),
		HubVersion: version.Version,
		Seen: func(req watch.Request) {
			if req.ID != "" { // an edge older than 5.0 has none; the notices do not depend on the register
				_ = machines.Of(env.Config).See(machines.Machine{ID: req.ID, Name: req.User + "@" + req.Edge, Version: req.Version})
			}
		},
		Beat: func() bool {
			if now, err := loadConfig(); err == nil && now.Role != config.RoleHub {
				return false
			}
			copyIfDue(env.Config)
			return true
		},
		Reserves:    machines.Of(env.Config).Reserves,
		Clip:        hubSlot(env.Config),
		ClipAllowed: livePolicy(env.Config.Policy.AllowClip, time.Now),
		ClipMax:     env.Config.Clip.MaxBytes(),
	}, []string{watch.Cap, clip.Cap}
}

// startCopies starts the copy to the reserves (provision) as a process of its own: it goes on when this session ends. Several
// sessions may start it at once, and only one does it. A variable in tests.
var startCopies = func() {
	if self, err := os.Executable(); err == nil {
		if cmd := procx.Outlive(exec.Command(self, "__copy-reserves")); cmd.Start() == nil {
			_ = cmd.Process.Release()
		}
	}
}

func copyIfDue(cfg *config.Config) {
	if due, err := machines.Of(cfg).CopiesDue(time.Now()); err != nil || len(due) == 0 {
		return
	}
	release, err := machines.LockCopies(0)
	if err != nil { // one is being made, and it may last longer than the time between two
		return
	}
	release()
	startCopies()
}

// loadConfig reads the configuration again (a variable in tests).
var loadConfig = config.Load

// runWatchClient is the session loop (replaceable in tests that exercise the edge wiring).
var runWatchClient = func(ctx context.Context, c *watch.Client) error { return c.Run(ctx) }

// livePolicy reports whether the clip policy is on, reading the configuration again at most once a second: a watch session
// lasts days and the policy may change meanwhile, while the slot is checked every 100 ms. When the file cannot be read, the last
// known value stands.
func livePolicy(initial bool, now func() time.Time) func() bool {
	var mu sync.Mutex
	on, checked := initial, now()
	return func() bool {
		mu.Lock()
		defer mu.Unlock()
		if t := now(); t.Sub(checked) >= time.Second {
			checked = t
			if cfg, err := loadConfig(); err == nil {
				on = cfg.Policy.AllowClip
			}
		}
		return on
	}
}

// hubSlot is the hub's clipboard slot: <hub home>/clip.
func hubSlot(cfg *config.Config) *clip.Slot {
	home, _ := os.UserHomeDir()
	return &clip.Slot{Dir: filepath.FromSlash(path.Join(layout.ForHub(cfg, home).Home, "clip"))}
}

func stateDir(cfg *config.Config) string {
	home, _ := os.UserHomeDir()
	return filepath.FromSlash(path.Join(layout.ForHub(cfg, home).Home, "watch"))
}

// errNoWatch: the hub's gitsi does not offer watch (it is outdated).
var errNoWatch = fault.New(fault.HubBinary, "the hub's gitsi does not offer watch", "on the hub: gitsi update -publish (with the current version)")

func watchCmd(ctx context.Context, env *module.Env, args []string) error {
	fs := module.NewFlagSet("watch", env.Stderr)
	tray := fs.Bool("tray", false, "run in the tray: the terminal is released and watch is quit from the icon's menu")
	autostart := fs.String("autostart", "", "(hub) start 'gitsi watch -tray' when you log on: on | off")
	rest, err := module.ParseInterleaved(fs, args)
	if err != nil {
		return err
	}
	if len(rest) > 0 {
		return errors.New("usage: gitsi watch [-tray]   (on the hub also: gitsi watch -autostart on|off)")
	}
	if *autostart != "" {
		return autostartCmd(env, *autostart)
	}
	if *tray && os.Getenv(childEnv) != "1" {
		return detach(env)
	}
	release, err := lock()
	if errors.Is(err, desktop.ErrRunning) {
		return errors.New("watch is already running on this machine (in the tray or in another terminal): quit it first")
	} else if err != nil {
		return err
	}
	defer func() { release() }()
	s, err := newSession(env, *tray)
	if err != nil {
		return err
	}
	defer s.close()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	s.cancel = cancel
	var replaced atomic.Bool
	s.restart = func(why string) { s.why.Store(&why); replaced.Store(true); cancel() }
	var watching sync.WaitGroup
	defer func() { cancel(); watching.Wait() }() // nothing of this command goes on after it returns
	if self, serr := os.Executable(); serr == nil {
		watching.Go(func() { runWatchBinary(ctx, self, binaryCheckEvery, func() { s.restart("gitsi was updated on disk") }) })
	}
	watching.Go(func() { s.watchHub(ctx, hubCheckEvery) })
	if env.Config.Role == config.RoleHub {
		err = s.runHub(ctx)
	} else {
		err = s.runEdge(ctx)
	}
	if replaced.Load() {
		s.printf("%s; restarting watch", *s.why.Load())
		err = watch.ErrRestart
	}
	if errors.Is(err, watch.ErrRestart) {
		s.close()
		release() // the new binary takes the lock
		return restartSelf(env, *tray)
	}
	if err != nil {
		s.printf("watch stopped: %v", err)
	}
	return err
}

// binaryCheckEvery is how often watch looks at its own executable (a variable in tests).
var binaryCheckEvery = 30 * time.Second

// watchBinary calls changed once when the file at path is no longer the one this process started from, which is what
// `gitsi update` (or `update -publish` on a hub) leaves behind. A cheap size and time comparison comes first and the hash only
// when they differ; an unreadable file is ignored, because a replacement in progress looks like that.
func watchBinary(ctx context.Context, path string, every time.Duration, changed func()) {
	start, err := os.Stat(path)
	if err != nil {
		return
	}
	sum, err := hashFile(path)
	if err != nil {
		return
	}
	tick := time.NewTicker(every)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		now, err := os.Stat(path)
		if err != nil || now.Size() == start.Size() && now.ModTime().Equal(start.ModTime()) {
			continue
		}
		again, err := hashFile(path)
		if err != nil {
			continue
		}
		if again != sum {
			changed()
			return
		}
		start = now // the same content with another time or size on disk: not to be read again
	}
}

// hashFile is install.FileSHA256, counted by tests.
var hashFile = install.FileSHA256

// runWatchBinary is the executable watcher used by watchCmd (replaceable in tests for the restart lifecycle).
var runWatchBinary = watchBinary

// runEdge listens to the hub's notices and, when enabled, shares the clipboard inside the same session.
func (s *session) runEdge(ctx context.Context) error {
	env := s.env
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	self, _ := os.Executable()
	sum, _ := install.FileSHA256(self)
	id := identity(sum)
	id.ID, _ = machines.LocalID() // without it the hub still serves this session, as it does for an older edge
	r := &reactor{cfg: env.Config.Watch, self: execSelf, fetch: fetchHere(env.Config.RemoteName, env.Config.Hub.HostAlias()),
		out: s.out, edge: id.User + "@" + id.Edge, now: time.Now, liveUpdate: func() bool { return s.liveConfig().Watch.AutoUpdate },
		liveMirror: func() bool { return s.liveConfig().Watch.Mirror },
		liveNotify: func() bool { return s.liveConfig().Watch.Notify },
		notify: func(title, message string) {
			s.mu.Lock()
			u := s.ui
			s.mu.Unlock()
			if u != nil && s.tray { // a notification is shown by the tray; in a terminal the line already printed is the notice
				u.Notify(title, message, false)
			}
		}}
	id.Reactions = r.names()
	var hubClip atomic.Bool // the hub of the current session shares its clipboard
	var told atomic.Bool    // the user was already told it does not
	reroute := &rerouter{}  // brings the sessions back from the tunnel once the hub's network answers again
	c := &watch.Client{
		Dial: reroute.track(func(ctx context.Context) (io.ReadWriter, func(), error) {
			conn, err := dialNeeding(ctx, env.Transport, watch.Cap, errNoWatch, clip.Cap)
			if err != nil {
				s.follow(ctx, err)
				return nil, nil, err
			}
			hubClip.Store(conn.Has(clip.Cap))
			if s.clipOn && !conn.Has(clip.Cap) && !told.Swap(true) {
				s.printf("the hub's gitsi does not offer the shared clipboard (it is older than 1.3.0): on the hub, gitsi update -publish")
			}
			return conn.RW, func() { conn.Close() }, nil
		}),
		Fatal:    fatal,
		Identity: id,
		React: func(ctx context.Context, e watch.Event) bool {
			switch e.Type { // the menu shows the news
			case watch.EvOutbox:
				s.background(func() { s.refreshMailbox(ctx) })
			case watch.EvJobDone:
				s.background(func() { s.refreshJobs(ctx) })
			case watch.EvRepo:
				s.background(func() { s.refreshRepos(ctx, true) })
			}
			return r.react(ctx, e)
		},
		StatePath: filepath.Join(home, ".gitsi", "watch-state.json"),
		Out:       s.out,
		Audit:     s.audit,
		Reserves:  machines.KeepReserves,
		Quit:      s.quitHint(),
		State:     s.setConnected,
	}
	if s.clipOn {
		c.Clip = func() bool { return hubClip.Load() }
		c.ClipMax = env.Config.Clip.MaxBytes()
		c.OnClip = func(ctx context.Context, it clip.Item, data []byte) { _ = s.sharer.Receive(ctx, it, data) }
		s.sharer.Send = c.SendClip
	}
	if err := s.startUI(ctx); err != nil {
		return err
	}
	s.startRelay(ctx, env, reroute)
	go reroute.run(ctx, env.Transport, s.printf)
	mirrorCtx, stopMirror := context.WithCancel(ctx)
	mirrorDone := make(chan struct{})
	go func() {
		defer close(mirrorDone)
		r.mirrorLoop(mirrorCtx) // its own connections: it goes on while the watch session reconnects
	}()
	err = runWatchClient(ctx, c)
	stopMirror()
	<-mirrorDone
	return err
}

// follow changes to the hub's new machine when err says that there is one. watch then starts again: everything it holds (the
// transport, the relay, the menu) was made for the hub it had.
func (s *session) follow(ctx context.Context, err error) {
	if s.env.Follow == nil || ctx.Err() != nil {
		return
	}
	cfg, lerr := loadConfig() // a copy: the one of this process is being read by others
	if lerr != nil || !cfg.Hub.SameHub(s.env.Config.Hub) {
		return // changed already: watchHub sees it
	}
	hub, ferr := s.env.Follow(ctx, cfg, err)
	if ferr != nil {
		s.printf("%s", watch.Printable(ferr.Error(), 500))
	}
	if hub != "" {
		s.restart("the hub is " + watch.Printable(hub, 100) + " now")
	}
}

// hubCheckEvery is how often watch looks at whether another gitsi command changed this machine's hub, or its role.
const hubCheckEvery = 5 * time.Second

func (s *session) watchHub(ctx context.Context, every time.Duration) {
	tick := time.NewTicker(every)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		cfg, err := loadConfig()
		if err != nil {
			continue
		}
		if cfg.Role != s.env.Config.Role || !cfg.Hub.SameHub(s.env.Config.Hub) {
			s.restart("this machine's hub changed")
			return
		}
		if cfg.Role == config.RoleHub { // also how a hub that was off finds out that another machine took its place
			copyIfDue(cfg)
		}
		s.sendUnsent(ctx)
	}
}

// fatal: errors that retrying does not fix (configuration, key, host key, hub's gitsi without watch). The network and a powered-off hub do get fixed.
func fatal(err error) bool {
	var re *proto.RemoteError
	if errors.As(err, &re) && re.Moved != nil {
		return false // the new hub may not answer yet: the next try follows it again
	}
	return errors.Is(err, errNoWatch) || fault.Permanent(err)
}

// identity is how this edge presents itself to the hub (shown by 'gitsi edges'). A name with odd characters is replaced.
func identity(sum string) watch.Request {
	edge, user := watch.LocalIdentity()
	return watch.Request{Edge: edge, User: user, Version: version.Version, SHA256: sum}
}

type edgeRow struct {
	Edge      string   `json:"edge"`
	User      string   `json:"user"`
	Version   string   `json:"version"`
	Connected bool     `json:"connected"`
	Since     string   `json:"since"`
	LastPing  string   `json:"last_ping"`
	Reactions []string `json:"reactions"`
}

// edgeRows reads, on the hub, the edges that have listened to it.
func edgeRows(cfg *config.Config) ([]edgeRow, error) {
	es, err := watch.Edges(stateDir(cfg), time.Now(), staleAfter)
	if err != nil {
		return nil, err
	}
	rows := []edgeRow{}
	for _, e := range es {
		rows = append(rows, edgeRow{e.Edge, e.User, e.Version, e.Connected, e.Since.Format(time.RFC3339), e.LastPing.Format(time.RFC3339), e.Reactions})
	}
	return rows, nil
}

func edgesCmd(ctx context.Context, env *module.Env, args []string) error {
	if len(args) > 0 {
		return errors.New("usage: gitsi edges")
	}
	var rows []edgeRow
	var err error
	onEdge := env.Config.Role == config.RoleEdge
	if onEdge {
		err = env.CallHub(ctx, "watch.edges", nil, &rows, nil)
	} else {
		rows, err = edgeRows(env.Config)
	}
	if err != nil {
		return err
	}
	if env.JSON {
		return env.PrintJSON(rows)
	}
	here := ""
	if onEdge {
		via := ""
		if transport.Tunneling(env.Transport) {
			via = " through the tunnel (" + env.Config.Hub.TunnelHost + ")"
		}
		fmt.Fprintf(env.Stdout, "Hub: %s@%s answers%s\n\n", env.Config.Hub.User, env.Config.Hub.Host, via)
		me := identity("")
		here = me.User + "@" + me.Edge
	}
	if len(rows) == 0 {
		fmt.Fprintln(env.Stdout, "No edge has listened yet. On the edge: gitsi watch")
		return nil
	}
	fmt.Fprintf(env.Stdout, "%-32s %-9s %-14s %-16s %s\n", "EDGE", "VERSION", "STATE", "LAST HEARTBEAT", "REACTIONS")
	for _, e := range rows {
		state := "disconnected"
		if e.Connected {
			state = "listening"
		}
		reac := strings.Join(e.Reactions, ", ")
		if reac == "" {
			reac = "-"
		}
		name := e.User + "@" + e.Edge
		if name == here {
			reac += "  (this machine)"
		}
		ping, _ := time.Parse(time.RFC3339, e.LastPing)
		// what other machines say about themselves reaches this terminal without control characters
		fmt.Fprintln(env.Stdout, watch.Printable(fmt.Sprintf("%-32s %-9s %-14s %-16s %s", name, e.Version, state, progress.Ago(time.Now(), ping), reac), 300))
	}
	return nil
}
