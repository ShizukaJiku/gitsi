// Package module defines the contract of gitsi's features.
//
// Each feature is a Module that declares its commands and the roles they apply to. Adding a capability = creating a package in
// internal/modules and registering it in internal/app.
package module

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/fault"
	"github.com/ShizukaJiku/gitsi/internal/hubclient"
	"github.com/ShizukaJiku/gitsi/internal/hubop"
	"github.com/ShizukaJiku/gitsi/internal/layout"
	"github.com/ShizukaJiku/gitsi/internal/machines"
	"github.com/ShizukaJiku/gitsi/internal/policy"
	"github.com/ShizukaJiku/gitsi/internal/progress"
	"github.com/ShizukaJiku/gitsi/internal/transport"
)

// Roles a command is available in.
type Roles uint8

const (
	Edge Roles = 1 << iota
	Hub
	Both = Edge | Hub
)

// Has reports whether the configured role is included.
func (r Roles) Has(role config.Role) bool {
	switch role {
	case config.RoleHub:
		return r&Hub != 0
	default:
		return r&Edge != 0
	}
}

// Env is what a command receives when it runs.
type Env struct {
	Stdin     io.Reader
	Stdout    io.Writer
	Stderr    io.Writer
	Config    *config.Config
	Transport transport.Transport // nil on the hub

	// Output mode, chosen with the global flags (gitsi -v | -q | --json <command>) or the GITSI_VERBOSE / GITSI_QUIET variables.
	// Commands honor them; none changes what it does, only what it reports.
	Verbose bool // detail: ssh commands run, timings
	Quiet   bool // no progress or side information: only results and errors
	JSON    bool // listings and diagnostics as JSON (for scripts)

	// LayoutFn discovers the hub's layout from the edge (set by app). The hub does not need it: it computes it from its config.
	LayoutFn func(ctx context.Context) (layout.Layout, error)
	// RefreshLayoutFn ignores the cache and asks the hub again; it also returns the version of the hub's gitsi. Diagnostics use it.
	RefreshLayoutFn func(ctx context.Context) (layout.Layout, string, error)
	// HubOps are the hub operations the modules declare (set by app); CallHub checks each one's policy feature with them.
	HubOps map[string]HubOp
	// Relay wraps the caller of a Quick operation so it can use a running watch's session (set by app); nil: always ssh.
	Relay func(transport.Caller) transport.Caller
	// Sessions gives a session with the hub's serve loop through a running watch's carrier (set by app); ok false when it cannot,
	// and nothing reached the hub. nil: always ssh. DialHub uses it.
	Sessions func(ctx context.Context, caps []string) (conn *hubclient.Conn, ok bool)

	// Follow makes this edge use the hub's new machine when err says that it changed, or that nobody answers (set by app). It returns
	// the new hub's label, "" when there is nothing to follow. cfg is brought up to date.
	Follow func(ctx context.Context, cfg *config.Config, err error) (string, error)

	// Restarted says that this command changed version by itself (ErrRestart): nobody may be looking, so a hub that does not answer
	// yet is waited for.
	Restarted bool

	progress *progress.Reporter
}

// Progress returns this command's progress reporter: it writes to stderr (never to stdout), redraws one line on a console and is
// silent with -q. It is created the first time it is asked for, with the global flags already applied.
func (e *Env) Progress() *progress.Reporter {
	if e.progress == nil {
		e.progress = progress.New(progress.Options{Out: e.Stderr, Quiet: e.Quiet, TTY: progress.IsTerminal(e.Stderr)})
	}
	return e.progress
}

// noHub explains a hub call without a transport instead of panicking: on an edge without a hub it says how to set one up; on a
// hub (which connects to nobody) it says the command belongs to the edge.
func (e *Env) noHub() error {
	if e.Config != nil && e.Config.Role == config.RoleHub {
		return errors.New("this command runs from the edge: this machine is the hub and connects to no other")
	}
	return fault.New(fault.NotConfigured, "this machine has no hub configured", "gitsi setup edge -host <hub-ip> -user <user>")
}

// RefreshHubLayout is HubLayout without the cache (for diagnostics): it asks the hub again and returns the version of its gitsi.
func (e *Env) RefreshHubLayout(ctx context.Context) (layout.Layout, string, error) {
	if e.RefreshLayoutFn != nil && e.Config.Role != config.RoleHub {
		return e.RefreshLayoutFn(ctx)
	}
	l, err := e.HubLayout(ctx)
	return l, "", err
}

// HubLayout returns where the repos, the mailbox, the jobs and the binary are ON THE HUB. On the hub it computes it from its own
// configuration; on the edge it asks the hub (with a cache), so the edge never configures someone else's paths.
func (e *Env) HubLayout(ctx context.Context) (layout.Layout, error) {
	if e.Config.Role == config.RoleHub {
		home, _ := os.UserHomeDir()
		return layout.ForHub(e.Config, home), nil
	}
	if e.LayoutFn != nil {
		return e.LayoutFn(ctx)
	}
	return layout.Layout{}, fault.New(fault.NotConfigured, "this machine has no hub configured", "gitsi setup edge -host <hub-ip> -user <user>")
}

// Debugf writes a diagnostic line to stderr, only with -v. It never clutters stdout.
func (e *Env) Debugf(format string, a ...any) {
	if e.Verbose {
		fmt.Fprintln(e.Stderr, "[v] "+fmt.Sprintf(format, a...))
	}
}

// PrintJSON writes v as indented JSON to stdout.
func (e *Env) PrintJSON(v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(e.Stdout, string(b))
	return err
}

// Command is a command-line command.
type Command struct {
	// Name is the command's name; when Group is not empty, it is the subcommand inside the group ("repo share" -> Name "share").
	Name    string
	Summary string
	Roles   Roles
	Hidden  bool
	// Group gathers commands of one workflow (setup, repo, svc, job). Empty: a top-level command.
	Group string
	// Shortcut also exposes Name at the top level, visible in the help (e.g. "gitsi sync" besides "gitsi repo sync").
	Shortcut bool
	// Feature, when not empty, requires that feature to be enabled in the policy. The dispatcher enforces it before Run: a new
	// command cannot "forget" the check.
	Feature policy.Feature
	// JSON: the command has a JSON form. The dispatcher refuses --json for the others instead of letting them print text.
	JSON bool
	// NeedsHub requires, on the edge, a configured hub (an available transport). It does not apply on the hub.
	NeedsHub bool
	// DirectSSH: it uses the hub's ssh without greeting gitsi there, so app checks first that this machine is still the hub.
	DirectSSH bool
	// WithoutHub says that with these arguments the command does not use the hub: NeedsHub and DirectSSH do not apply then.
	WithoutHub func(args []string) bool
	Run        func(ctx context.Context, env *Env, args []string) error
	// Flags are the command's options ("-dir", "-keep"...), for tab completion. A test compares them with its FlagSet.
	Flags []string
	// Complete proposes values for the argument after args (service names, repos, config keys...). Optional; tab completion calls
	// it with a short deadline, so it must not wait longer than a quick query.
	Complete func(ctx context.Context, env *Env, args []string) []string
}

// Module groups related commands.
type Module interface {
	Name() string
	Commands() []Command
}

// HubOp is an operation the hub serves to an edge through `gitsi __hub` (docs/HUB-OPS.md), declared by the module that owns
// it. Run validates its own arguments (hubop.Args, safe.*) and takes every hub path from env.HubLayout, never from args.
type HubOp struct {
	Name string // "<area>.<verb>"
	// Feature is the edge's policy feature the operation needs ("" when none). CallHub checks it on the edge before calling,
	// whatever the command declares: the policy is the edge's opt-in (docs/HUB-OPS.md, trust boundary).
	Feature policy.Feature
	// Quick marks a short, read-only answer (a list, a status): the edge may send it through the session `watch` keeps instead of a
	// new ssh (internal/opsrelay). Anything long, with effects or with a large answer stays out.
	Quick bool
	// OnReserve: a machine prepared to become the hub (gitsi setup hub -reserve) serves it too, so that the hub can copy to it.
	OnReserve bool
	Run       func(ctx context.Context, env *Env, args json.RawMessage, emit func(hubop.Event)) (any, error)
}

// IndexHubOps indexes operations by name (Env.HubOps).
func IndexHubOps(ops []HubOp) map[string]HubOp {
	m := make(map[string]HubOp, len(ops))
	for _, op := range ops {
		m[op.Name] = op
	}
	return m
}

// HubOpsProvider is optional: a Module whose operations the hub serves.
type HubOpsProvider interface {
	HubOps() []HubOp
}

// CallHub asks the hub, from the edge, for one operation (docs/HUB-OPS.md) and decodes its result into result. onEvent
// receives its progress (nil: ignored); the hub's diagnostics show with -v.
func (e *Env) CallHub(ctx context.Context, op string, args, result any, onEvent func(hubop.Event)) error {
	decl, ok := e.HubOps[op]
	if !ok {
		return fmt.Errorf("internal error: the hub operation %s is not declared by any module", op)
	}
	if decl.Feature != "" {
		if err := policy.Check(e.Config.Policy, decl.Feature); err != nil {
			return err
		}
	}
	if e.Transport == nil {
		return e.noHub()
	}
	c, ok := e.Transport.(transport.Caller)
	if !ok {
		return errors.New("this connection to the hub cannot run hub operations")
	}
	lay, err := e.HubLayout(ctx)
	if err != nil {
		return err
	}
	if decl.Quick && e.Relay != nil {
		c = e.Relay(c)
	}
	err = hubop.Call(ctx, c, lay.Binary, op, args, result, onEvent, func(line string) { e.Debugf("hub: %s", line) })
	if r, ok := c.(interface{ Relayed() bool }); ok && r.Relayed() {
		e.Debugf("hub: %s went through the session of watch (no new ssh)", op)
	}
	return err
}

// DialHub opens a session with the hub's `gitsi serve --stdio` for a command that uses it briefly (the mailbox, the greeting):
// through a running watch's carrier when it has one, otherwise over a new ssh, exactly as hubclient.Dial. Sessions that last as
// long as a terminal (watch itself, an agent session, the gateway) and diagnostics of the ssh path keep calling hubclient.Dial,
// so their life never depends on another process.
func (e *Env) DialHub(ctx context.Context, caps ...string) (*hubclient.Conn, error) {
	if e.Transport == nil {
		return nil, e.noHub()
	}
	if e.Sessions != nil {
		if c, ok := e.Sessions(ctx, caps); ok {
			e.Debugf("hub: session through the carrier of watch (no new ssh)")
			return c, nil
		}
	}
	return hubclient.Dial(ctx, e.Transport, caps...)
}

// HubLookup is how the hub finds an operation by name, for `gitsi __hub` and for an operations session alike: the role is checked
// here, so there is one gate whichever way the request arrives.
func HubLookup(env *Env, ops map[string]HubOp) hubop.Lookup {
	return func(name string) (hubop.Handler, error) {
		if op := ops[name]; op.OnReserve && env.Config.Role != config.RoleHub && env.Config.Reserve.Host != "" {
			return func(ctx context.Context, args json.RawMessage, emit func(hubop.Event)) (any, error) {
				own := *env // its layout is this machine's, not its hub's
				own.LayoutFn = func(context.Context) (layout.Layout, error) {
					home, err := os.UserHomeDir()
					return layout.ForHub(env.Config, home), err
				}
				return op.Run(ctx, &own, args, emit)
			}, nil
		}
		if env.Config.Role != config.RoleHub {
			if m, ok := machines.Elsewhere(env.Config); ok {
				moved, _ := json.Marshal(m)
				return nil, &hubop.Error{Code: hubop.CodeForbidden, Message: m.MovedMessage(), Moved: moved, Exit: fault.NotConfigured.ExitCode()}
			}
			return nil, &hubop.Error{Code: hubop.CodeForbidden, Message: "this machine is not a hub (its role is " + string(env.Config.Role) + ")",
				Hint: "check the hub's address on the edge (gitsi config show), or set this machine up with: gitsi setup hub"}
		}
		op, ok := ops[name]
		if !ok {
			return nil, &hubop.Error{Code: hubop.CodeUnknownOp, Message: "this hub has no operation " + name,
				Hint: "publish the same gitsi on both machines: on the hub, gitsi update -publish"}
		}
		return func(ctx context.Context, args json.RawMessage, emit func(hubop.Event)) (any, error) {
			return op.Run(ctx, env, args, emit)
		}, nil
	}
}

// ParseInterleaved parses mixed flags and positionals ("send a.txt -name x b.txt"), which flag does not allow. It returns the
// positionals in order. "--" ends the flags.
func ParseInterleaved(fs *flag.FlagSet, args []string) ([]string, error) {
	var tail []string
	for i, a := range args {
		if a == "--" {
			args, tail = args[:i], args[i+1:]
			break
		}
	}
	var pos []string
	for len(args) > 0 {
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		args = fs.Args()
		if len(args) == 0 {
			break
		}
		if strings.HasPrefix(args[0], "-") && len(args[0]) > 1 {
			continue // flag will consume it
		}
		pos = append(pos, args[0])
		args = args[1:]
	}
	return append(pos, tail...), nil
}

// ErrRestart asks gitsi to run the same command again with the version now on disk and the configuration of now. Only a command that
// stays open returns it, once it has nothing to cut.
var ErrRestart = errors.New("starting again")

// ExitError asks gitsi to exit with a specific code without printing a message (e.g. the remote command's code).
type ExitError struct{ Code int }

func (e *ExitError) Error() string { return "exit code " + strconv.Itoa(e.Code) }

// Index interprets an argument as a position in a listing ("2" = the second): digits only, 1 to 3 of them, and greater than zero.
// Ids have 8 or 16 hexadecimal characters, so a short number is never mistaken for an id in practice.
func Index(arg string) (int, bool) {
	if len(arg) == 0 || len(arg) > 3 {
		return 0, false
	}
	n := 0
	for _, r := range arg {
		if r < '0' || r > '9' {
			return 0, false
		}
		n = n*10 + int(r-'0')
	}
	return n, n > 0
}
