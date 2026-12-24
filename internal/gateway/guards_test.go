package gateway

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/hubclient"
	"github.com/ShizukaJiku/gitsi/internal/testhome"
)

func refusedWith(t *testing.T, name string, err error, want string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("%s: got %v, want %q", name, err, want)
	}
}

// The edge listens only on loopback (CONTRIBUTING.md), whatever it is asked for.
func TestEdgeControlListensOnLoopbackOnly(t *testing.T) {
	err := Run(t.Context(), Options{Edge: true, ID: "laptop", Token: strings.Repeat("t", 32), Listen: "192.0.2.1:9000"},
		func(context.Context) (*hubclient.Conn, error) { return nil, errors.New("no hub") })
	refusedWith(t, "public listener", err, "the edge must use loopback")
}

// A peer cannot make a stream buffer more than its window, and a closed stream sends nothing more.
func TestStreamLimits(t *testing.T) {
	m := newMux(&bytes.Buffer{})
	s := m.add(1)
	if err := s.receive(make([]byte, window)); err != nil {
		t.Fatal(err)
	}
	refusedWith(t, "over the window", s.receive([]byte("x")), "exceeded its window")
	s.Close()
	if n, err := s.Write([]byte("x")); n != 0 || !errors.Is(err, errStreamClosed) {
		t.Errorf("write after close: %d %v", n, err)
	}
}

// What devstack may not do to a hub's listeners or an edge's targets. Nothing changes when it is refused.
func TestDevstackCommandRefusals(t *testing.T) {
	name, other := DevstackListenerName("shop", "db"), DevstackListenerName("shop", "mq")
	mine := &DevstackListener{Port: testhome.FreePort(), Network: "loopback", Edge: "laptop", Revision: 1}
	dir := t.TempDir()
	cfg := empty()
	// made by hand under a devstack-like name: it has a local destination
	cfg.Listeners[name] = listener{Port: mine.Port, Network: "loopback", Consumer: name, Active: "local", Local: endpoint{Address: "127.0.0.1:9"}}
	hub := &runtime{ctx: t.Context(), opts: Options{Directory: dir}, path: filepath.Join(dir, "state.json"), history: newHistory(dir),
		networks: map[string]network{"loopback": {Bind: netip.MustParseAddr("127.0.0.1")}}, state: state{Trusted: map[string]string{}}.publish(cfg)}
	edge := &runtime{ctx: t.Context(), opts: Options{Edge: true, Directory: dir}, path: hub.path, history: hub.history, state: state{}.publish(empty())}
	one := func(n string, l *DevstackListener) map[string]*DevstackListener {
		return map[string]*DevstackListener{n: l}
	}
	before := hub.state.Current

	_, err := edge.devstackListeners(Command{Action: "snapshot", Before: one(other, nil)})
	refusedWith(t, "listeners on an edge", err, "requires a hub")
	_, err = hub.devstackListeners(Command{Action: "snapshot", Before: one(name, nil)})
	refusedWith(t, "a hand-made listener", err, "owned outside devstack")
	_, err = hub.devstackListeners(Command{Action: "remove", Before: one(other, nil), After: one(other, nil)})
	refusedWith(t, "action", err, "invalid devstack listener update")
	_, err = hub.devstackListeners(Command{Action: "apply", Before: one(other, nil), After: one(name, nil)})
	refusedWith(t, "scope", err, "invalid devstack listener scope")
	_, err = hub.devstackListeners(Command{Action: "apply", Before: one(other, nil), After: one(other, mine)})
	refusedWith(t, "edge not there", err, "unavailable edge target")

	draft := copyConfig(hub.state.active())
	draft.Listeners[other] = listener{Port: 9, Network: "loopback"}
	hub.state.Draft = &draft
	hub.edges = map[string]*edgeSession{"laptop": {catalog: map[string]offer{other: {Consumer: other, Revisions: []uint64{1}}}}}
	_, err = hub.devstackListeners(Command{Action: "apply", Before: one(other, nil), After: one(other, mine)})
	refusedWith(t, "pending changes", err, "pending gateway changes")

	probe := Command{Name: other, Edge: "laptop", Revision: 1}
	_, err = edge.devstackProbe(probe)
	refusedWith(t, "probe on an edge", err, "invalid devstack probe")
	for field, bad := range map[string]Command{"name": {Name: "api", Edge: "laptop", Revision: 1},
		"edge": {Name: other, Edge: "../x", Revision: 1}, "revision": {Name: other, Edge: "laptop"}} {
		_, err = (&runtime{ctx: t.Context(), state: hub.state}).devstackProbe(bad)
		refusedWith(t, "probe "+field, err, "invalid devstack probe")
	}

	_, err = hub.devstackTargets(Command{Targets: map[string]string{other: "127.0.0.1:9"}})
	refusedWith(t, "targets on a hub", err, "requires an edge")
	_, err = edge.devstackTargets(Command{Targets: map[string]string{other: "0.0.0.0:9"}})
	refusedWith(t, "target address", err, "invalid devstack target")
	pending := empty()
	edge.state.Draft = &pending
	_, err = edge.devstackTargets(Command{Targets: map[string]string{other: "127.0.0.1:9"}})
	refusedWith(t, "edge with a draft", err, "pending configuration")

	if hub.state.Current != before || len(edge.state.active().Targets) != 0 {
		t.Error("a refused command changed the configuration")
	}
}

// What can change while a switch to the edge is being probed: the configuration and what the edge offers.
func TestSwitchIsRefusedWhenThingsChangeUnderIt(t *testing.T) {
	for want, change := range map[string]func(hub *runtime){
		"configuration changed while switching": func(hub *runtime) { draft := empty(); hub.state.Draft = &draft },
		"edge stopped offering this target":     func(hub *runtime) { hub.edges["laptop"].catalog = nil },
	} {
		near, far := net.Pipe()
		t.Cleanup(func() { near.Close(); far.Close() })
		hubMux, edgeMux := newMux(near), newMux(far)
		cfg := empty()
		cfg.Listeners["db"] = listener{Port: 9, Network: "loopback", Consumer: "web", Active: "local",
			Local: endpoint{Address: "127.0.0.1:9"}, Remote: endpoint{Edge: "laptop", Target: "db", Revision: 1}}
		dir := t.TempDir()
		hub := &runtime{ctx: t.Context(), path: filepath.Join(dir, "state.json"), history: newHistory(dir),
			state: state{Trusted: map[string]string{}}.publish(cfg),
			edges: map[string]*edgeSession{"laptop": {mux: hubMux, catalog: map[string]offer{"db": {Consumer: "web", Revisions: []uint64{1}}}}}}
		go edgeMux.run(func() {}, func(m message) error {
			hub.mu.Lock()
			change(hub)
			hub.mu.Unlock()
			return edgeMux.send(message{Type: "opened", Stream: m.Stream})
		})
		go hubMux.run(func() {}, func(m message) error { hubMux.answered(m); return nil })
		_, err := hub.switchProfile(Command{Name: "db", Profile: "edge"})
		refusedWith(t, want, err, want)
	}
}

// Every condition on an address and a configuration, one invalid value each.
func TestAddressAndConfigurationRefusals(t *testing.T) {
	long := strings.Repeat("a.", 127) + "a" // 255 characters, every label valid
	for _, address := range []string{"127.0.0.1:0", "127.0.0.1:65536", long + ":80"} {
		if addressOK(address) {
			t.Errorf("accepted %.40q", address)
		}
	}
	networks := map[string]network{"loopback": {Bind: netip.MustParseAddr("127.0.0.1")}}
	good := listener{Port: 8000, Network: "loopback", Consumer: "web", Active: "local", Local: endpoint{Address: "127.0.0.1:9"},
		Remote: endpoint{Edge: "laptop", Target: "db", Revision: 1}}
	with := func(change func(*listener)) configuration {
		c, l := empty(), good
		change(&l)
		c.Listeners["api"] = l
		return c
	}
	if err := validate(with(func(*listener) {}), false, networks); err != nil {
		t.Fatal(err)
	}
	many := empty()
	for i := range maxEntries + 1 {
		many.Targets[fmt.Sprintf("t%d", i)] = target{Address: "127.0.0.1:9", Consumer: "web"}
	}
	refusedWith(t, "too many", validate(many, true, networks), "too many gateway entries")
	for _, port := range []int{0, 65536} {
		refusedWith(t, "port", validate(with(func(l *listener) { l.Port = port }), false, networks), "invalid listener")
	}
	refusedWith(t, "consumer", validate(with(func(l *listener) { l.Consumer = "a b" }), false, networks), "invalid listener")
	twice := with(func(*listener) {})
	twice.Listeners["other"] = good
	refusedWith(t, "same address", validate(twice, false, networks), "duplicate listener address")
	refusedWith(t, "local address", validate(with(func(l *listener) { l.Local.Address = "nowhere" }), false, networks), "valid local address")
}

// Messages and destinations from the other machine that are refused before anything is dialed.
func TestPeerInputRefusals(t *testing.T) {
	refused := errors.New("reached the permission check")
	e := &Egress{Allowed: func() error { return refused }}
	_, _, err := e.dial(t.Context(), "example.com:0")
	refusedWith(t, "egress destination", err, "invalid destination")
	_, _, err = (&buildProxy{directory: t.TempDir()}).dial(t.Context(), "example.com:0")
	refusedWith(t, "proxy destination", err, "invalid destination")

	opener, _, ended := linkRig(t, echo)
	if err := opener.mux.send(message{Type: "bogus"}); err != nil {
		t.Fatal(err)
	}
	// both sides end, in any order: only the one that got the message says why
	refusedWith(t, "session message", errors.Join(within(t, "link", ended), within(t, "link", ended)), "invalid message in the session")

	near, far := net.Pipe()
	t.Cleanup(func() { near.Close(); far.Close() })
	server := make(chan error, 1)
	go func() {
		server <- ServeEgress(context.Background(), NewLink(far, nil), func() ([]string, error) { return []string{"example.com"}, nil })
	}()
	asking := NewLink(near, func() { near.Close() })
	go asking.Serve(context.Background(), nil)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	_, err = asking.Open(ctx, "example.com:0")
	refusedWith(t, "hub side destination", err, "invalid destination")

	ours, other := httptest.NewServer(aProxy), httptest.NewServer(http.NotFoundHandler())
	defer ours.Close()
	defer other.Close()
	_, port, _ := net.SplitHostPort(ours.Listener.Addr().String())
	for url, want := range map[string][2]bool{ours.URL: {true, false}, "http://localhost:" + port: {false, true}, other.URL: {false, true}} {
		if answers, gone := proxyAnswers(url); answers != want[0] || gone != want[1] {
			t.Errorf("%s: answers %v, gone %v", url, answers, gone)
		}
	}
}

// The edge ends a build proxy session on a message that is not a request to open.
func TestBuildProxySessionRefusesOtherMessages(t *testing.T) {
	near, far := net.Pipe()
	t.Cleanup(func() { near.Close(); far.Close() })
	closed := make(chan struct{})
	var once sync.Once
	go func() {
		if _, err := read(far); err == nil {
			_ = write(far, message{Type: "ready", ID: "http://127.0.0.1:1"})
			_ = newMux(far).send(message{Type: "bogus"})
		}
		_, _ = io.Copy(io.Discard, far)
	}()
	_, stop, err := OfferBuildHosts(t.Context(), near, func() { once.Do(func() { close(closed); near.Close() }) }, t.TempDir(), "", nil, func() bool { return true })
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Fatal("the session went on")
	}
}

// The hub drops an edge that announces a catalog it cannot keep.
func TestHubDropsAnInvalidCatalog(t *testing.T) {
	near, far := net.Pipe()
	t.Cleanup(func() { near.Close(); far.Close() })
	dir := t.TempDir()
	hub := &runtime{ctx: t.Context(), history: newHistory(dir), edges: map[string]*edgeSession{}, state: state{Trusted: map[string]string{"laptop": "secret"}}.publish(empty())}
	done := make(chan struct{})
	go func() { defer close(done); hub.registerEdge(far, message{ID: "laptop"}, "secret") }()
	defer hub.workers.Wait()
	if reply, err := read(near); err != nil || reply.Type != "ready" {
		t.Fatal(reply, err)
	}
	go func() { _, _ = io.Copy(io.Discard, near) }()
	if err := newMux(near).send(message{Type: "catalog", Catalog: map[string]offer{"a b": {Consumer: "web"}}}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		far.Close()
		<-done
		t.Fatal("the edge stayed registered")
	}
}
