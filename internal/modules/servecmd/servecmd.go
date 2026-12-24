// Package servecmd exposes `gitsi serve --stdio`: the hub side of the protocol, which the edge runs over SSH. It is not a
// network server: it only reads stdin and writes stdout, so it opens no port.
package servecmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"slices"
	"strconv"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/cleanup"
	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/hub"
	"github.com/ShizukaJiku/gitsi/internal/hubop"
	"github.com/ShizukaJiku/gitsi/internal/layout"
	"github.com/ShizukaJiku/gitsi/internal/machines"
	"github.com/ShizukaJiku/gitsi/internal/module"
	"github.com/ShizukaJiku/gitsi/internal/opsrelay"
	"github.com/ShizukaJiku/gitsi/internal/proto"
	"github.com/ShizukaJiku/gitsi/internal/version"
)

// Factory creates a session's handler and the capabilities it announces. It receives the environment because it needs the
// configuration (mailbox folder), which does not exist yet when the modules are registered.
type Factory func(env *module.Env) (hub.Router, []string)

type mod struct{ factories []Factory }

// New returns the module. Each factory contributes a handler (mailbox, watch...) that shares the session; with none, greeting only.
func New(fs ...Factory) module.Module { return mod{factories: fs} }

func (mod) Name() string { return "serve" }

func (m mod) Commands() []module.Command {
	return []module.Command{{
		Name:    "serve",
		Summary: "(hub) serve the protocol over stdin/stdout; the edge runs it over SSH",
		Roles:   module.Both, // a hub with no saved role still shows as an edge; serve must answer anyway
		Hidden:  true,
		Run:     m.run,
		Flags:   []string{"-stdio"},
	}}
}

func (m mod) run(ctx context.Context, env *module.Env, args []string) error {
	fs := module.NewFlagSet("serve", env.Stderr) // stdout belongs to the protocol only
	stdio := fs.Bool("stdio", false, "serve over stdin/stdout (the only mode)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if !*stdio {
		return errors.New("use 'gitsi serve --stdio' (there is no network mode: the hub opens no ports)")
	}
	var gone *proto.ErrorPayload
	if m, ok := machines.Elsewhere(env.Config); ok {
		moved, err := json.Marshal(m)
		if err != nil {
			return err
		}
		gone = &proto.ErrorPayload{Message: m.MovedMessage(), Moved: moved}
	} else if h := env.Config.Hub; env.Config.Role == config.RoleEdge && h.Host != "" { // what an edge left here nobody would read
		portFlag := ""
		if h.Port != 0 && h.Port != 22 {
			portFlag = fmt.Sprintf(" -port %d", h.Port)
		}
		gone = &proto.ErrorPayload{Message: fmt.Sprintf("this machine is not a hub: it is an edge of %s@%s. To use that one: gitsi setup edge -host %s -user %s%s", h.User, h.Host, h.Host, h.User, portFlag)}
	}
	home, _ := os.UserHomeDir()
	cleanup.HubAuto(layout.ForHub(env.Config, home), time.Now()) // the hub's retention; no background processes
	exe, _ := os.Executable()
	cfgPath, _ := config.Path()
	stale := filesChanged(exe, cfgPath)
	cfg, mux := m.config(env, hubInfo(env.Config), stale)
	cfg.Log, cfg.Moved, cfg.Reserve = env.Stderr, gone, env.Config.Reserve.Host != ""
	if mux != nil {
		// A session the edge's watch holds can carry whole sessions (internal/opsrelay): each one is this same serve loop, with its
		// own handlers (some keep state per session) and without a carrier inside, so nothing nests. Its trace is not written: no
		// one reads this process's stderr for it.
		info := cfg.Info
		carrier := opsrelay.Carrier{Stale: stale, Serve: func(ctx context.Context, rw io.ReadWriter) error {
			inner, innerMux := m.config(env, info, stale)
			inner.Handler = append(hub.Mux{carriedGuard{}}, innerMux...)
			return hub.Serve(ctx, rw, rw, inner)
		}}
		cfg.Handler = append(mux, carrier)
		cfg.Caps = append(cfg.Caps, opsrelay.SessionCap)
	}
	// the wire is base64 text (proto.Armor): the remote shell may reinterpret binary bytes
	return hub.Serve(ctx, proto.NewArmorReader(env.Stdin), proto.NewArmorWriter(env.Stdout), cfg)
}

// filesChanged reports, each time it is called, whether any of paths changed since it was made: its size or modification time,
// or a missing file that appeared. Here: the hub's gitsi replaced by an update, or its configuration edited.
func filesChanged(paths ...string) func() bool {
	stamp := func() []string {
		s := make([]string, len(paths))
		for i, p := range paths {
			if fi, err := os.Stat(p); err == nil && p != "" {
				s[i] = strconv.FormatInt(fi.Size(), 10) + " " + fi.ModTime().String()
			}
		}
		return s
	}
	start := stamp()
	return func() bool { return !slices.Equal(stamp(), start) }
}

// carriedGuard refuses, inside a carried session, what must keep a session of its own: an agent session (D43: only its owner
// opens it, in a terminal, and nothing else carries it), watch's notices, the gateway and another carrier. It comes first in the
// mux, so it answers before the handler that would serve the kind; the session goes on.
type carriedGuard struct{}

func (carriedGuard) Handles(k proto.Kind) bool {
	switch k {
	case proto.KindAgent, proto.KindWatch, proto.KindGateway, proto.KindSession:
		return true
	}
	return false
}

func (carriedGuard) Handle(_ context.Context, f proto.Frame, _ io.Writer) error {
	return fmt.Errorf("frame %d does not travel through the session of watch: it needs a session of its own over ssh", f.Kind)
}

// config is one serve session's configuration: fresh handlers from the factories, and the capabilities they announce. mux is its
// Handler, nil without factories. stale is what ends an operations session (opsrelay.Router).
func (m mod) config(env *module.Env, info map[string]string, stale func() bool) (cfg hub.Config, mux hub.Mux) {
	cfg = hub.Config{Agent: "gitsi/" + version.Version, Info: info}
	for _, f := range m.factories {
		h, caps := f(env)
		if ops, ok := h.(opsrelay.Router); ok {
			ops.Stale = stale
			h = ops
		}
		mux = append(mux, h)
		cfg.Caps = append(cfg.Caps, caps...)
	}
	if mux != nil {
		cfg.Handler = mux
	}
	return cfg, mux
}

// hubInfo is what this hub announces to the edge: its folder layout (decided here, not on the edge), its version, its system
// and the version of the hub operations contract it serves.
func hubInfo(cfg *config.Config) map[string]string {
	home, _ := os.UserHomeDir()
	info := layout.ForHub(cfg, home).Info()
	info["version"] = version.String()
	info["os"], info["arch"] = runtime.GOOS, runtime.GOARCH
	if id, err := machines.LocalID(); err == nil && cfg.Role == config.RoleHub {
		info["id"] = id
		if m, err := machines.KnownMandate(); err == nil && m.Hub.ID == id {
			info["term"] = strconv.Itoa(m.Term)
		}
	}
	info[hubop.InfoKey] = strconv.Itoa(hubop.Version)
	return info
}
