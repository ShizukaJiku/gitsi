package gateway

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/hubclient"
	"github.com/ShizukaJiku/gitsi/internal/localauth"
	"github.com/ShizukaJiku/gitsi/internal/transport"
)

// DialHub opens the capability through the standard Gitsi SSH client.
type DialHub func(context.Context) (*hubclient.Conn, error)

type runtime struct {
	opts         Options
	ctx          context.Context
	stop         context.CancelFunc
	key          string
	mu           sync.Mutex
	path         string
	state        state
	networks     map[string]network
	sockets      map[string]net.Listener
	edges        map[string]*edgeSession
	servedSince  map[string]time.Time // edge/target: when that edge began offering it (while it does)
	lastServed   map[string]time.Time // edge/target: the last time that edge offered it (kept after it stops)
	edgeNames    map[string]string    // edge id -> the machine it declared (user@machine), kept after it leaves
	unused       map[string]time.Time
	unbound      map[string]string // why nothing listens on the address of a listener
	history      *history
	connected    bool
	edgeStatus   string
	workers      sync.WaitGroup
	slots        chan struct{}
	controlSlots chan struct{}
}

const maxStreams = 128

// Run starts the configured role in the foreground and closes its sessions on cancellation.
func Run(ctx context.Context, o Options, dial DialHub) (err error) {
	if o.Edge && (!identifier.MatchString(o.ID) || (len(o.Token) < 32 && o.IdentityFile == "") || dial == nil) {
		return errors.New("edge startup requires -id and a configured Gitsi hub and SSH identity")
	}
	bind := o.Listen
	if bind == "" {
		bind = o.Control
	}
	host, _, err := net.SplitHostPort(bind)
	ip, ipErr := netip.ParseAddr(host)
	if err != nil || ipErr != nil || o.Edge && !ip.IsLoopback() {
		return errors.New("control listener needs a literal IP and port; the edge must use loopback")
	}
	for address, handler := range o.Providers {
		if !loopbackName(address) || handler == nil {
			return errors.New("a provider needs a loopback host:port")
		}
	}
	if err := os.MkdirAll(o.Directory, 0700); err != nil {
		return err
	}
	started := false
	defer func() {
		if err != nil && !started { // gateway logs tells it when nobody saw the window it started in
			appendLog(o.Directory, logEntry{Event: "start-failed", Result: err.Error(), At: time.Now().UTC()})
		}
	}()
	ctl, err := net.Listen("tcp", bind)
	if err != nil {
		return fmt.Errorf("listen for gateway control: %w", portTaken(ctx, o, bind, err))
	}
	defer ctl.Close()
	key, err := localKey(o.Directory, true)
	if err != nil {
		return err
	}
	networks, err := loadNetworks(o.Networks)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	r := &runtime{
		opts: o, ctx: ctx, stop: cancel, key: key, networks: networks,
		path: filepath.Join(o.Directory, "state.json"), sockets: map[string]net.Listener{},
		edges: map[string]*edgeSession{}, unused: map[string]time.Time{},
		history: newHistory(o.Directory), slots: make(chan struct{}, maxStreams), controlSlots: make(chan struct{}, 256),
	}
	r.state, err = loadState(r.path)
	if err != nil {
		return err
	}
	if err := validate(r.state.active(), o.Edge, networks); err != nil {
		return err
	}
	opened, err := r.prepareSockets(r.state.active(), true)
	if err != nil {
		return err
	}
	r.mu.Lock()
	r.installSockets(opened)
	r.mu.Unlock()
	closeControl := context.AfterFunc(ctx, func() { ctl.Close() })
	defer closeControl()
	if o.Edge {
		r.start(func() { r.edgeLoop(dial) })
	} else {
		r.start(func() {
			for transport.Sleep(r.ctx, rebindEvery) {
				r.mu.Lock()
				r.rebind()
				r.mu.Unlock()
			}
		})
	}
	started = true
	// from now on the CLI asks this gateway to prove itself before it sends anything (Call)
	if err := os.WriteFile(filepath.Join(o.Directory, provesItself), nil, 0o600); err != nil {
		return err
	}
	var listenErr error
	for {
		conn, err := ctl.Accept()
		if err != nil {
			if !errors.Is(err, net.ErrClosed) && transport.Sleep(ctx, acceptRetry) {
				continue
			}
			if ctx.Err() == nil {
				listenErr = err
			}
			break
		}
		select {
		case r.controlSlots <- struct{}{}:
			r.start(func() { defer func() { <-r.controlSlots }(); r.acceptControl(conn) })
		default:
			conn.Close()
		}
	}
	cancel()
	r.mu.Lock()
	for _, socket := range r.sockets {
		socket.Close()
	}
	r.mu.Unlock()
	r.workers.Wait()
	return listenErr
}

func (r *runtime) start(fn func()) {
	r.workers.Go(fn)
}

func (r *runtime) acceptControl(conn net.Conn) {
	defer conn.Close()
	closeOnStop := context.AfterFunc(r.ctx, func() { conn.Close() })
	defer closeOnStop()
	conn.SetDeadline(time.Now().Add(8 * time.Second))
	first, err := read(conn)
	if err != nil {
		return
	}
	switch first.Type {
	case "admin":
		if !equal(r.key, first.Key) || first.Command == nil {
			_ = write(conn, message{Type: "result", Failure: wrongKey, ID: provesItself})
			return
		}
		r.answer(conn, *first.Command)
	case "hello":
		if len(first.ID) < 16 || len(first.ID) > 64 ||
			write(conn, message{Type: "proof", Key: localauth.MAC(r.key, []byte(controlRole), []byte(first.ID))}) != nil {
			return
		}
		signed, err := read(conn)
		var cmd Command
		if err != nil || signed.Type != "signed" {
			return
		}
		if !equal(localauth.MAC(r.key, []byte(first.ID), signed.Data), signed.Key) || json.Unmarshal(signed.Data, &cmd) != nil {
			_ = write(conn, message{Type: "result", Failure: wrongKey})
			return
		}
		r.answer(conn, cmd)
	case "register":
		if !r.opts.Edge {
			r.registerEdge(conn, first, r.authenticateEdge(conn, first, first.ID))
		}
	}
}

// answer runs an authenticated command and sends its result.
func (r *runtime) answer(conn net.Conn, cmd Command) {
	conn.SetDeadline(time.Now().Add(23 * time.Second))
	data, err := r.execute(cmd)
	result := message{Type: "result", Data: data}
	if err != nil {
		result.Failure = err.Error()
	}
	_ = write(conn, result)
	if cmd.Verb == "down" && err == nil {
		r.stop()
	}
}

// prepareSockets opens what cfg listens on. One port taken by another program does not stop the rest: when the gateway starts, or in a
// change that has nothing to do with it, that listener is left out and says so (unbound).
func (r *runtime) prepareSockets(cfg configuration, starting bool) (map[string]net.Listener, error) {
	unbound := map[string]string{}
	opened := make(map[string]net.Listener, len(cfg.Listeners))
	for name, entry := range cfg.Listeners {
		address := bindAddress(entry, r.networks)
		if current := r.sockets[address]; current != nil {
			opened[address] = current
			continue
		}
		socket, err := net.Listen("tcp", address)
		if _, known := r.unbound[address]; err != nil && (starting || known) {
			unbound[address] = err.Error()
			if starting {
				appendLog(r.opts.Directory, logEntry{Event: "listen-failed", Listener: name, Result: err.Error(), At: time.Now().UTC()})
			}
			continue
		}
		if err != nil {
			r.closeNew(opened)
			return nil, fmt.Errorf("listen on %s: %w", address, err)
		}
		opened[address] = socket
	}
	r.unbound = unbound
	return opened, nil
}

// rebindEvery is how often a taken port is tried again.
const rebindEvery = 10 * time.Second

// rebind opens the ports that were taken and no longer are. The caller holds r.mu.
func (r *runtime) rebind() {
	if len(r.unbound) == 0 || r.ctx.Err() != nil {
		return
	}
	if opened, err := r.prepareSockets(r.state.active(), false); err == nil {
		r.installSockets(opened)
	}
}

func (r *runtime) closeNew(sockets map[string]net.Listener) {
	for address, socket := range sockets {
		if socket != r.sockets[address] {
			socket.Close()
		}
	}
}

func (r *runtime) installSockets(sockets map[string]net.Listener) {
	for address, old := range r.sockets {
		if sockets[address] != old {
			old.Close()
		}
	}
	for address, socket := range sockets {
		if r.sockets[address] != socket {
			r.start(func() { r.serveListener(address, socket) })
		}
	}
	r.sockets = sockets
}

func (r *runtime) commit(next state, rebind bool) error {
	if rebind && r.ctx.Err() != nil {
		return r.ctx.Err()
	}
	var opened map[string]net.Listener
	if rebind {
		var err error
		opened, err = r.prepareSockets(next.active(), false)
		if err != nil {
			return err
		}
	}
	if err := next.save(r.path); err != nil {
		r.closeNew(opened)
		return err
	}
	r.state = next
	if rebind {
		r.installSockets(opened)
	}
	return nil
}

// acceptRetry is the wait after an Accept that failed with the socket still open (no file descriptors left).
const acceptRetry = 200 * time.Millisecond

func (r *runtime) serveListener(address string, socket net.Listener) {
	for {
		client, err := socket.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) || !transport.Sleep(r.ctx, acceptRetry) {
				return
			}
			continue
		}
		r.mu.Lock()
		var name string
		var entry listener
		if r.sockets[address] == socket {
			for candidate, current := range r.state.active().Listeners {
				if bindAddress(current, r.networks) == address {
					name, entry = candidate, current
					break
				}
			}
		}
		revision := r.state.Current
		r.mu.Unlock()
		remote, ok := client.RemoteAddr().(*net.TCPAddr)
		if name == "" || !ok || !r.networks[entry.Network].Source.Contains(remote.AddrPort().Addr().Unmap()) {
			client.Close()
			continue
		}
		select {
		case r.slots <- struct{}{}:
			r.start(func() { defer func() { <-r.slots }(); r.forward(client, name, entry, revision) })
		default:
			client.Close()
		}
	}
}

func (r *runtime) forward(client net.Conn, name string, entry listener, revision uint64) {
	defer client.Close()
	ctx, cancel := context.WithTimeout(r.ctx, openTimeout)
	defer cancel()
	event := logEntry{ID: rand.Text(), Listener: name, Consumer: entry.Consumer, Profile: entry.Active, RouteRevision: revision}
	var err error
	if entry.Active == "edge" {
		event.Destination = entry.Remote.Edge + "/" + entry.Remote.Target
		event.Revision = entry.Remote.Revision
	} else {
		event.Destination = entry.Local.Address
	}
	finish := r.history.track(event)
	if entry.Active == "edge" {
		var s *stream
		s, err = r.open(ctx, entry.Remote, entry.Consumer, event.ID, false)
		if err == nil {
			r.history.attach(event.ID, s)
			err = relayTCP(r.ctx, client, s)
		}
	} else {
		var server net.Conn
		server, err = (&net.Dialer{}).DialContext(ctx, "tcp", entry.Local.Address)
		if err == nil {
			err = relayTCP(r.ctx, client, server)
		}
	}
	if err != nil {
		finish("failed")
	} else {
		finish("closed")
	}
}
