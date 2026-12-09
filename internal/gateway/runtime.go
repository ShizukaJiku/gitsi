package gateway

import (
	"bytes"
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
)

// DialHub opens the capability through the standard Gitsi SSH client.
type DialHub func(context.Context) (*hubclient.Conn, error)

type logEntry struct {
	ID            string    `json:"connection_id"`
	Event         string    `json:"event"`
	Listener      string    `json:"listener,omitempty"`
	Consumer      string    `json:"consumer,omitempty"`
	Destination   string    `json:"destination,omitempty"`
	Profile       string    `json:"profile,omitempty"`
	Revision      uint64    `json:"revision,omitempty"`
	RouteRevision uint64    `json:"route_revision,omitempty"`
	Result        string    `json:"result,omitempty"`
	At            time.Time `json:"at"`
	Duration      int64     `json:"duration_ms,omitempty"`
}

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
	unused       map[string]time.Time
	connections  map[string]logEntry
	flows        map[string]*stream // the stream of each tracked connection that crosses the SSH session
	logs         []logEntry
	connected    bool
	edgeStatus   string
	workers      sync.WaitGroup
	slots        chan struct{}
	controlSlots chan struct{}
}

const maxStreams = 128

// Run starts the configured role in the foreground and closes its sessions on cancellation.
func Run(ctx context.Context, o Options, dial DialHub) error {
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
	ctl, err := net.Listen("tcp", bind)
	if err != nil {
		return fmt.Errorf("listen for gateway control: %w", err)
	}
	defer ctl.Close()
	if err := os.MkdirAll(o.Directory, 0700); err != nil {
		return err
	}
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
		connections: map[string]logEntry{}, flows: map[string]*stream{}, slots: make(chan struct{}, maxStreams), controlSlots: make(chan struct{}, 256),
	}
	r.state, err = loadState(r.path)
	if err != nil {
		return err
	}
	r.readLogs()
	if err := validate(r.state.active(), o.Edge, networks); err != nil {
		return err
	}
	opened, err := r.prepareSockets(r.state.active())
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
	}
	var listenErr error
	for {
		conn, err := ctl.Accept()
		if err != nil {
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
			_ = write(conn, message{Type: "result", Failure: "gateway control authentication failed"})
			return
		}
		conn.SetDeadline(time.Now().Add(23 * time.Second))
		data, err := r.execute(*first.Command)
		result := message{Type: "result", Data: data}
		if err != nil {
			result.Failure = err.Error()
		}
		_ = write(conn, result)
		if first.Command.Verb == "down" && err == nil {
			r.stop()
		}
	case "register":
		if !r.opts.Edge {
			r.registerEdge(conn, first, r.authenticateEdge(conn, first, first.ID))
		}
	}
}

func (r *runtime) prepareSockets(cfg configuration) (map[string]net.Listener, error) {
	opened := make(map[string]net.Listener, len(cfg.Listeners))
	for _, entry := range cfg.Listeners {
		address := bindAddress(entry, r.networks)
		if current := r.sockets[address]; current != nil {
			opened[address] = current
			continue
		}
		socket, err := net.Listen("tcp", address)
		if err != nil {
			r.closeNew(opened)
			return nil, fmt.Errorf("listen on %s: %w", address, err)
		}
		opened[address] = socket
	}
	return opened, nil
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
		opened, err = r.prepareSockets(next.active())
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

func (r *runtime) serveListener(address string, socket net.Listener) {
	for {
		client, err := socket.Accept()
		if err != nil {
			return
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
	finish := r.track(event)
	if entry.Active == "edge" {
		var s *stream
		s, err = r.open(ctx, entry.Remote, entry.Consumer, event.ID, false)
		if err == nil {
			r.attach(event.ID, s)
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

func (r *runtime) track(event logEntry) func(string) {
	event.At, event.Event = time.Now().UTC(), "opened"
	r.mu.Lock()
	r.connections[event.ID] = event
	r.log(event)
	r.mu.Unlock()
	return func(result string) {
		r.mu.Lock()
		defer r.mu.Unlock()
		delete(r.connections, event.ID)
		delete(r.flows, event.ID)
		event.Event, event.Result, event.Duration = "closed", result, time.Since(event.At).Milliseconds()
		event.At = time.Now().UTC()
		r.log(event)
	}
}

// attach links a tracked connection to its stream, so connection list can tell how its data flows.
func (r *runtime) attach(id string, s *stream) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.connections[id]; ok {
		r.flows[id] = s
	}
}

// connectionView is an active connection and, when it crosses the SSH session, how its data flows.
type connectionView struct {
	logEntry
	Flow *flowState `json:"flow,omitempty"`
}

func (r *runtime) connectionList() map[string]connectionView {
	views := make(map[string]connectionView, len(r.connections))
	for id, entry := range r.connections {
		view := connectionView{logEntry: entry}
		if s := r.flows[id]; s != nil {
			f := s.flow()
			view.Flow = &f
		}
		views[id] = view
	}
	return views
}

func (r *runtime) readLogs() {
	for _, suffix := range []string{".1", ""} {
		raw, err := os.ReadFile(filepath.Join(r.opts.Directory, "connections.log"+suffix))
		if err != nil {
			continue
		}
		lines := len(raw)
		if lines > 2<<20 {
			raw = raw[lines-(2<<20):]
		}
		var current logEntry
		for _, line := range bytes.Split(raw, []byte{10}) {
			if json.Unmarshal(line, &current) == nil {
				r.addLog(current)
			}
			current = logEntry{}
		}
	}
}

func (r *runtime) addLog(event logEntry) {
	r.logs = append(r.logs, event)
	if len(r.logs) > 512 {
		r.logs = r.logs[len(r.logs)-512:]
	}
}

func (r *runtime) log(event logEntry) {
	r.addLog(event)
	appendLog(r.opts.Directory, event)
}

var logFile sync.Mutex

func appendLog(directory string, event logEntry) {
	logFile.Lock()
	defer logFile.Unlock()
	path := filepath.Join(directory, "connections.log")
	if stat, err := os.Stat(path); err == nil && stat.Size() >= 1<<20 {
		if err := os.Rename(path, path+".1"); err != nil {
			return
		}
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err == nil {
		_ = json.NewEncoder(f).Encode(event)
		_ = f.Close()
	}
}
