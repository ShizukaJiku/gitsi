package servecmd

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/gateway"
	"github.com/ShizukaJiku/gitsi/internal/hub"
	"github.com/ShizukaJiku/gitsi/internal/hubclient"
	"github.com/ShizukaJiku/gitsi/internal/module"
	"github.com/ShizukaJiku/gitsi/internal/opsrelay"
	"github.com/ShizukaJiku/gitsi/internal/proto"
)

func TestServeStdioWritesOnlyFramesToStdout(t *testing.T) {
	var in bytes.Buffer
	proto.WriteJSON(proto.NewArmorWriter(&in), proto.KindHello, proto.Hello{Version: proto.Version, Agent: "edge"})
	var out, errb bytes.Buffer
	env := &module.Env{Stdin: &in, Stdout: &out, Stderr: &errb, Config: config.Default()}

	m := mod{}
	if err := m.run(context.Background(), env, []string{"--stdio"}); err != nil {
		t.Fatal(err)
	}
	// everything on stdout must read as frames: a single Hello from the hub
	r := proto.NewArmorReader(&out)
	f, err := proto.ReadFrame(r)
	if err != nil || f.Kind != proto.KindHello {
		t.Fatalf("%+v %v", f, err)
	}
	if _, err := proto.ReadFrame(r); err != io.EOF {
		t.Fatalf("stdout has bytes that are not frames: %v", err)
	}
}

func TestServeRequiresStdioAndIsHubOnlyAndHidden(t *testing.T) {
	env := &module.Env{Stdin: strings.NewReader(""), Stdout: io.Discard, Stderr: io.Discard, Config: config.Default()}
	m := mod{}
	if err := m.run(context.Background(), env, nil); err == nil {
		t.Fatal("without --stdio it must fail: there is no network mode")
	}
	c := m.Commands()[0]
	if c.Roles != module.Both || !c.Hidden {
		t.Fatalf("serve hidden and available on both roles: %+v", c)
	}
}

// `serve` announces the layout the hub decides (its configuration), not one asked for from the edge.
func TestServeAnnouncesTheHubLayout(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("the hub's profile is a Windows one (USERPROFILE); the hub only runs on Windows")
	}
	t.Setenv("USERPROFILE", `C:\Users\hubuser`)
	for name, tc := range map[string]struct {
		cfg   func(*config.Config)
		repos string
		home  string
	}{
		"default":            {func(c *config.Config) {}, "C:/Users/hubuser/.gitsi/repos", "C:/Users/hubuser/.gitsi"},
		"own repos_dir":      {func(c *config.Config) { c.ReposDir = "D:/my/repos" }, "D:/my/repos", "C:/Users/hubuser/.gitsi"},
		"home and repos_dir": {func(c *config.Config) { c.Home, c.ReposDir = "E:/g", "E:/r" }, "E:/r", "E:/g"},
	} {
		var in bytes.Buffer
		proto.WriteJSON(proto.NewArmorWriter(&in), proto.KindHello, proto.Hello{Version: proto.Version, Agent: "edge"})
		var out, errb bytes.Buffer
		cfg := config.Default()
		tc.cfg(cfg)
		env := &module.Env{Stdin: &in, Stdout: &out, Stderr: &errb, Config: cfg}
		m := mod{}
		if err := m.run(context.Background(), env, []string{"--stdio"}); err != nil {
			t.Fatal(err)
		}
		f, err := proto.ReadFrame(proto.NewArmorReader(&out))
		if err != nil {
			t.Fatal(err)
		}
		var h proto.Hello
		json.Unmarshal(f.Payload, &h)
		if h.Info["layout.repos"] != tc.repos || h.Info["layout.home"] != tc.home || h.Info["layout.binary"] != tc.home+"/gitsi.exe" ||
			h.Info["layout.mailbox"] != tc.home+"/mailbox" || h.Info["layout.jobs"] != tc.home+"/jobs" || h.Info["version"] == "" {
			t.Errorf("%s: %+v", name, h.Info)
		}
	}
}

// The greeting tells the edge what it needs before choosing what to run: the hub's system and the hub operations it serves.
func TestHubInfoAnnouncesSystemAndHubOps(t *testing.T) {
	info := hubInfo(config.Default())
	if info["os"] != runtime.GOOS || info["arch"] != runtime.GOARCH || info["hub-ops"] != "1" || info["layout.repos"] == "" {
		t.Fatalf("%v", info)
	}
}

type pipeRW struct {
	io.Reader
	io.Writer
}

type nopRouter struct{}

func (nopRouter) Handles(proto.Kind) bool                              { return false }
func (nopRouter) Handle(context.Context, proto.Frame, io.Writer) error { return nil }

// A session that watch holds can carry whole serve sessions: each one greets with this hub's capabilities, has handlers of its
// own (the factories run again: some handlers keep state per session) and offers no carrier inside.
func TestServeCarriesWholeSessionsWithTheirOwnHandlers(t *testing.T) {
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var made atomic.Int32
	m := New(func(*module.Env) (hub.Router, []string) { made.Add(1); return nopRouter{}, []string{"fake"} }).(mod)
	env := &module.Env{Stdin: inR, Stdout: outW, Stderr: io.Discard, Config: config.Default()}
	done := make(chan error, 1)
	go func() { done <- m.run(ctx, env, []string{"--stdio"}); outW.Close() }()
	wire := proto.Armor(pipeRW{outR, inW})
	h, err := proto.ClientHello(wire, proto.Hello{Agent: "edge"})
	if err != nil || !slices.Contains(h.Caps, "fake") || !slices.Contains(h.Caps, opsrelay.SessionCap) {
		t.Fatalf("outer greeting %+v, %v", h, err)
	}
	if err := proto.WriteJSON(wire, proto.KindSession, struct{}{}); err != nil {
		t.Fatal(err)
	}
	link := gateway.NewLink(wire, func() { inW.Close() })
	go func() { _ = link.Serve(ctx, nil) }()
	st, err := link.Open(ctx, "serve")
	if err != nil {
		t.Fatal(err)
	}
	c, err := hubclient.Over(ctx, st, "watch", "fake")
	if err != nil {
		t.Fatal(err)
	}
	if !c.Has("fake") || c.Has(opsrelay.SessionCap) || c.Hello.Info["version"] == "" || made.Load() != 2 {
		t.Fatalf("inner greeting %+v, handlers made %d", c.Hello, made.Load())
	}
	c.Close()
	inW.Close()
	if err := <-done; err != nil {
		t.Fatalf("serve ended with %v", err)
	}
}

// An agent session (D43), watch's notices, the gateway and another carrier never travel inside a carried session: the hub answers
// an error before any handler sees the frame, and the session goes on.
func TestACarriedSessionRefusesWhatNeedsItsOwnSession(t *testing.T) {
	for _, k := range []proto.Kind{proto.KindAgent, proto.KindWatch, proto.KindGateway, proto.KindSession} {
		if !(carriedGuard{}).Handles(k) {
			t.Errorf("kind %d must be refused inside a carried session", k)
		}
	}
	for _, k := range []proto.Kind{proto.KindList, proto.KindPutBegin, proto.KindGetBegin, proto.KindOp, proto.KindMirror} {
		if (carriedGuard{}).Handles(k) {
			t.Errorf("kind %d must be served inside a carried session", k)
		}
	}
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var served atomic.Int32
	m := New(func(*module.Env) (hub.Router, []string) { return takeAll{&served}, []string{"fake"} }).(mod)
	env := &module.Env{Stdin: inR, Stdout: outW, Stderr: io.Discard, Config: config.Default()}
	go func() { _ = m.run(ctx, env, []string{"--stdio"}); outW.Close() }()
	wire := proto.Armor(pipeRW{outR, inW})
	if _, err := proto.ClientHello(wire, proto.Hello{Agent: "edge"}); err != nil {
		t.Fatal(err)
	}
	if err := proto.WriteJSON(wire, proto.KindSession, struct{}{}); err != nil {
		t.Fatal(err)
	}
	link := gateway.NewLink(wire, func() { inW.Close() })
	go func() { _ = link.Serve(ctx, nil) }()
	st, err := link.Open(ctx, "serve")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	c, err := hubclient.Over(ctx, st, "watch")
	if err != nil {
		t.Fatal(err)
	}
	if err := proto.WriteJSON(c.RW, proto.KindAgent, struct{}{}); err != nil {
		t.Fatal(err)
	}
	if f, err := proto.ReadFrame(c.RW); err != nil || f.Kind != proto.KindError || served.Load() != 0 {
		t.Fatalf("kind %d, err %v, served %d: the agent frame must be refused before its handler", f.Kind, err, served.Load())
	}
	if err := proto.WriteJSON(c.RW, proto.KindList, struct{}{}); err != nil {
		t.Fatal(err)
	}
	if f, err := proto.ReadFrame(c.RW); err != nil || f.Kind != proto.KindOK || served.Load() != 1 {
		t.Fatalf("kind %d, err %v, served %d: the session must go on", f.Kind, err, served.Load())
	}
}

// takeAll serves every kind but the carrier's with an OK, counting what reached it.
type takeAll struct{ n *atomic.Int32 }

func (takeAll) Handles(k proto.Kind) bool { return k != proto.KindSession }
func (t takeAll) Handle(_ context.Context, _ proto.Frame, w io.Writer) error {
	t.n.Add(1)
	return proto.WriteFrame(w, proto.Frame{Kind: proto.KindOK})
}

// The hub's gitsi or its configuration changing on disk is what makes a long serve loop stale.
func TestFilesChangedSeesAReplacedFile(t *testing.T) {
	dir := t.TempDir()
	exe, cfg := filepath.Join(dir, "gitsi.exe"), filepath.Join(dir, "config.json")
	for _, p := range []string{exe, cfg} {
		if err := os.WriteFile(p, []byte("v1"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	changed := filesChanged(exe, cfg, filepath.Join(dir, "missing"))
	if changed() {
		t.Fatal("nothing changed yet")
	}
	if err := os.WriteFile(exe, []byte("v2, a new build"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !changed() {
		t.Fatal("a replaced binary is a change")
	}
}

// The operations session gets the same guard as the carrier.
func TestOperationsSessionsWatchTheHubsFiles(t *testing.T) {
	m := New(func(*module.Env) (hub.Router, []string) { return opsrelay.Router{}, nil }).(mod)
	_, mux := m.config(&module.Env{Config: config.Default()}, nil, func() bool { return true })
	if r, ok := mux[0].(opsrelay.Router); !ok || r.Stale == nil || !r.Stale() {
		t.Fatalf("%+v", mux[0])
	}
}
