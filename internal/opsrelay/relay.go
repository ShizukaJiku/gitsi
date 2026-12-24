package opsrelay

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/fsx"
	"github.com/ShizukaJiku/gitsi/internal/gateway"
	"github.com/ShizukaJiku/gitsi/internal/hubop"
	"github.com/ShizukaJiku/gitsi/internal/localauth"
	"github.com/ShizukaJiku/gitsi/internal/proto"
)

// Dialer opens a session with the hub that has announced Cap (the caller checks it) and returns what closes it.
type Dialer func(ctx context.Context) (io.ReadWriter, func(), error)

// Relay is the edge's side, run by `watch`: it keeps one operations session with the hub and serves the CLI on 127.0.0.1.
type Relay struct {
	Dir  string // where the endpoint is published (DefaultDir)
	Hub  string // HubID of the hub Dial reaches
	Dial Dialer
	// Link, optional, opens the session that carries whole serve sessions: already greeted, with SessionCap checked and the
	// KindSession frame sent, so what follows is a gateway.Link. nil: the relay serves operations only.
	Link Dialer
	Logf func(format string, a ...any) // nil: silent

	mu   sync.Mutex
	sess *session
	link *gateway.Link
	// carried counts the sessions the link carries now; drained, when set, closes the link once that count reaches zero.
	carried int
	drained func()
	unlink  func() // closes link
	key     string
	conn    chan struct{} // slots for clients at once
}

const maxClients = 16

// role is what the relay proves to be to a CLI.
const role = "relay"

// Run serves until ctx ends. It returns an error only when it could not start listening.
func (r *Relay) Run(ctx context.Context) error {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	defer ln.Close()
	r.key = localauth.NewKey()
	r.conn = make(chan struct{}, maxClients)
	file := filepath.Join(r.Dir, endpointName)
	data, _ := json.Marshal(endpoint{Hub: r.Hub, Port: ln.Addr().(*net.TCPAddr).Port, Key: r.key, Sessions: r.Link != nil})
	if err := os.MkdirAll(r.Dir, 0o700); err != nil {
		return err
	}
	if err := fsx.WriteFileAtomic(file, data, 0o600); err != nil {
		return err
	}
	defer os.Remove(file)
	stop := context.AfterFunc(ctx, func() { ln.Close() })
	defer stop()
	go r.maintain(ctx)
	if r.Link != nil {
		go r.maintainLink(ctx)
	}
	for {
		c, err := ln.Accept()
		if err != nil {
			return nil // closed with ctx
		}
		select {
		case r.conn <- struct{}{}:
			go func() { defer func() { <-r.conn }(); r.client(ctx, c) }()
		default:
			c.Close()
		}
	}
}

func (r *Relay) logf(format string, a ...any) {
	if r.Logf != nil {
		r.Logf(format, a...)
	}
}

// keep runs use with each session dial opens and closes it after: it dials again when the session ends or dial fails, until ctx
// ends. unsupported is dial's error for a hub that does not offer it.
func (r *Relay) keep(ctx context.Context, name string, dial Dialer, unsupported error, use func(rw io.ReadWriter, closeFn func())) {
	wait := time.Second
	for ctx.Err() == nil {
		pause := wait
		rw, closeFn, err := dial(ctx)
		switch {
		case err == nil:
			use(rw, closeFn)
			closeFn()
			wait, pause = time.Second, time.Second
		case errors.Is(err, unsupported):
			pause = 10 * time.Minute // an older hub does not change while watch runs
		default:
			wait = min(wait*2, 30*time.Second)
		}
		if err != nil {
			r.logf("%s: %v", name, err)
		}
		select {
		case <-ctx.Done():
		case <-time.After(pause):
		}
	}
}

// maintain keeps a session while it can; between attempts a CLI finds the relay unavailable and goes through ssh on its own.
func (r *Relay) maintain(ctx context.Context) {
	r.keep(ctx, "operations session", r.Dial, ErrNoOps, func(rw io.ReadWriter, _ func()) {
		s := newSession(rw)
		r.mu.Lock()
		r.sess = s
		r.mu.Unlock()
		select {
		case <-s.dead:
		case <-ctx.Done():
		}
		r.mu.Lock()
		r.sess = nil
		r.mu.Unlock()
	})
}

func (r *Relay) current() *session {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.sess
}

// message is one line the relay sends a client. T: "go" (forwarded to the hub), "err" (D: stderr bytes), "done" (D: stdout),
// "busy" or "unavailable" (nothing ran), "lost" (forwarded, the session ended), "denied".
type message struct {
	T string `json:"t"`
	D []byte `json:"d,omitempty"`
}

func (r *Relay) client(ctx context.Context, c net.Conn) {
	defer c.Close()
	if ap, err := netip.ParseAddrPort(c.RemoteAddr().String()); err != nil || !ap.Addr().IsLoopback() {
		return
	}
	rd := bufio.NewReader(c)
	enc := json.NewEncoder(c)
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	body, err := localauth.Receive(rd, c, r.key, role, hubop.MaxRequest)
	if err != nil {
		if errors.Is(err, localauth.ErrDenied) {
			_ = enc.Encode(message{T: "denied"})
		}
		return
	}
	if isSessionRequest(body) {
		r.session(ctx, c, enc)
		return
	}
	s := r.current()
	if s == nil {
		_ = enc.Encode(message{T: "unavailable"})
		return
	}
	started := time.Now()
	id, call, err := s.start(body)
	if err != nil {
		t := "unavailable"
		if errors.Is(err, errBusy) {
			t = "busy"
		}
		_ = enc.Encode(message{T: t})
		return
	}
	defer s.finish(id, call)
	_ = c.SetDeadline(time.Time{})
	if enc.Encode(message{T: "go"}) != nil {
		s.cancel(id)
		return
	}
	timeout := time.NewTimer(opTimeout)
	defer timeout.Stop()
	gone := make(chan struct{}) // the CLI went away (its command was interrupted): the hub stops the operation
	go func() { _, _ = io.Copy(io.Discard, rd); close(gone) }()
	for {
		select {
		case o := <-call.out:
			if enc.Encode(answer(o)) != nil || o.Done {
				return
			}
		case <-s.dead:
			for { // what arrived before the session ended still counts
				select {
				case o := <-call.out:
					if m := answer(o); o.Done {
						_ = enc.Encode(m)
						return
					}
				default:
					_ = enc.Encode(message{T: "lost"})
					return
				}
			}
		case <-gone:
			s.cancel(id)
			return
		case <-timeout.C: // the hub did not answer in time: the CLI reports it unanswered, as with a broken ssh
			s.doubt(started)
			s.cancel(id)
			_ = enc.Encode(message{T: "lost"})
			return
		case <-ctx.Done():
			return
		}
	}
}

// answer is what the client is told of a frame of the hub.
func answer(o outFrame) message {
	switch {
	case o.Busy:
		return message{T: "busy"}
	case o.Done:
		return message{T: "done", D: o.Out}
	}
	return message{T: "err", D: o.Err}
}

var errBusy = errors.New("too many operations at once")

// session is the edge's end of one operations session with the hub.
type session struct {
	rw   io.ReadWriter
	wmu  sync.Mutex
	mu   sync.Mutex
	next uint32
	live map[uint32]*call
	dead chan struct{}
	once sync.Once

	retired bool      // no more operations go here: it ends once live is empty
	heard   time.Time // the last frame of the hub
}

type call struct {
	out  chan outFrame
	gone chan struct{}
}

func newSession(rw io.ReadWriter) *session {
	s := &session{rw: rw, live: map[uint32]*call{}, dead: make(chan struct{})}
	go s.read()
	return s
}

func (s *session) fail() { s.once.Do(func() { close(s.dead) }) }

func (s *session) write(k proto.Kind, v any) error {
	s.wmu.Lock()
	defer s.wmu.Unlock()
	return proto.WriteJSON(s.rw, k, v)
}

func (s *session) start(body []byte) (uint32, *call, error) {
	select {
	case <-s.dead:
		return 0, nil, errors.New("the session ended")
	default:
	}
	s.mu.Lock()
	if s.retired {
		s.mu.Unlock()
		return 0, nil, errors.New("the hub is retiring the session")
	}
	if len(s.live) >= maxConcurrent {
		s.mu.Unlock()
		return 0, nil, errBusy
	}
	s.next++
	id := s.next
	c := &call{out: make(chan outFrame, 32), gone: make(chan struct{})}
	s.live[id] = c
	s.mu.Unlock()
	if err := s.write(proto.KindOp, opFrame{S: id, Body: body}); err != nil {
		s.fail()
		s.finish(id, c)
		return 0, nil, fmt.Errorf("the session ended: %w", err)
	}
	return id, c, nil
}

func (s *session) finish(id uint32, c *call) {
	s.mu.Lock()
	if s.live[id] == c {
		delete(s.live, id)
		close(c.gone)
	}
	s.endIfRetired()
	s.mu.Unlock()
}

// endIfRetired ends a retired session without operations; the caller holds s.mu.
func (s *session) endIfRetired() {
	if s.retired && len(s.live) == 0 {
		s.fail()
	}
}

// doubt retires a session that has said nothing since an operation without an answer started: the connection may be dead, and the
// next command must not wait for it too.
func (s *session) doubt(since time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.retired = s.retired || s.heard.Before(since)
}

func (s *session) cancel(id uint32) { _ = s.write(proto.KindOpCancel, cancelFrame{S: id}) }

func (s *session) read() {
	defer s.fail()
	for {
		f, err := proto.ReadFrame(s.rw)
		if err != nil || f.Kind == proto.KindError {
			return
		}
		if f.Kind != proto.KindOpOut {
			continue
		}
		var o outFrame
		if json.Unmarshal(f.Payload, &o) != nil {
			return
		}
		s.mu.Lock()
		s.heard = time.Now()
		c := s.live[o.S]
		s.retired = s.retired || o.Retire
		s.endIfRetired()
		s.mu.Unlock()
		if c == nil {
			continue // its client left
		}
		select {
		case c.out <- o:
		case <-c.gone:
		}
	}
}
