package opsrelay

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/gateway"
	"github.com/ShizukaJiku/gitsi/internal/localauth"
	"github.com/ShizukaJiku/gitsi/internal/proto"
)

// SessionCap is the capability a hub announces when one of its serve sessions can carry whole serve sessions (KindSession).
const SessionCap = "session/1"

// ErrNoSessions is what a link Dialer returns when the hub does not announce SessionCap (its gitsi is older than 4.0): the relay
// then asks again only rarely, as with ErrNoOps.
var ErrNoSessions = errors.New("the hub's gitsi does not carry sessions inside a session (it is older than 4.0)")

// sessionTarget is the only stream a carrier serves: one `gitsi serve --stdio` session, greeting included.
const sessionTarget = "serve"

// sessionRequest is the body a CLI sends the relay to ask for a session instead of an operation. It is not a hub operation
// envelope (it has no "op"), and only a relay whose endpoint says Sessions is ever sent one.
var sessionRequest = []byte(`{"session":"serve"}`)

// Carrier is the hub's side of KindSession: a hub.Router and hub.SessionHandler that turns the rest of the session into a
// gateway.Link and serves each stream the edge opens with Serve, a complete serve loop of its own (greeting, capabilities,
// handlers). The edge's watch holds the session; the hub never opens a stream.
type Carrier struct {
	Serve func(ctx context.Context, rw io.ReadWriter) error
	// Stale, optional, says the hub changed since this carrier's serve loop started (its gitsi updated, its configuration
	// edited): a session it served would answer with the old version and layout, so it gives none and the command uses ssh.
	Stale func() bool
}

// Handles implements hub.Router.
func (Carrier) Handles(k proto.Kind) bool { return k == proto.KindSession }

// Handle implements hub.Handler: the frame only makes sense as the one that takes the session over.
func (Carrier) Handle(context.Context, proto.Frame, io.Writer) error {
	return errors.New("a session frame outside a session carrier")
}

// TakesOver implements hub.SessionHandler.
func (Carrier) TakesOver(k proto.Kind) bool { return k == proto.KindSession }

// HandleSession implements hub.SessionHandler. It returns when the edge closes the session, once every inner session has ended.
func (c Carrier) HandleSession(ctx context.Context, _ proto.Frame, in io.Reader, out io.Writer) error {
	return gateway.NewLink(proto.ReadWriter{Reader: in, Writer: out}, nil).Serve(ctx, func(ctx context.Context, target string, accept func() (io.ReadWriteCloser, error)) error {
		if target != sessionTarget {
			return errors.New("this hub carries only serve sessions")
		}
		if c.Stale != nil && c.Stale() {
			return errors.New("the hub's gitsi or its configuration changed since the session of watch started")
		}
		rw, err := accept()
		if err != nil {
			return err
		}
		err = c.Serve(ctx, rw)
		// a clean end of input, not a discarded stream: the edge reads everything the session wrote before it learns it ended
		if cw, ok := rw.(interface{ CloseWrite() error }); ok {
			_ = cw.CloseWrite()
		}
		return err
	})
}

// maintainLink keeps the session that carries whole sessions while it can, as maintain does for operations.
func (r *Relay) maintainLink(ctx context.Context) {
	wait := time.Second
	for ctx.Err() == nil {
		rw, closeFn, err := r.Link(ctx)
		if err != nil {
			r.logf("session carrier: %v", err)
			pause := wait
			if errors.Is(err, ErrNoSessions) {
				pause = 10 * time.Minute // an older hub does not change while watch runs
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(pause):
			}
			wait = min(wait*2, 30*time.Second)
			continue
		}
		wait = time.Second
		link := gateway.NewLink(rw, closeFn)
		r.mu.Lock()
		r.link = link
		r.mu.Unlock()
		_ = link.Serve(ctx, nil) // this side only opens streams; it returns when the session ends
		r.mu.Lock()
		r.link, r.drained = nil, nil
		r.mu.Unlock()
		closeFn()
		select {
		case <-ctx.Done():
		case <-time.After(time.Second):
		}
	}
}

func (r *Relay) currentLink() *gateway.Link {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.link
}

// Drain retires the link without cutting what it carries: it gives no new session (a command then goes through ssh) and
// closeFn runs once the sessions it carries end, at once when there are none. watch uses it to leave the tunnel.
func (r *Relay) Drain(closeFn func()) {
	r.mu.Lock()
	r.link = nil
	if r.carried > 0 {
		r.drained = closeFn
		r.mu.Unlock()
		return
	}
	r.mu.Unlock()
	closeFn()
}

// carry takes the current link for one session; done must be called when the session ends.
func (r *Relay) carry() (link *gateway.Link, done func()) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.link == nil {
		return nil, nil
	}
	r.carried++
	return r.link, func() {
		r.mu.Lock()
		r.carried--
		var closeFn func()
		if r.carried == 0 {
			closeFn, r.drained = r.drained, nil
		}
		r.mu.Unlock()
		if closeFn != nil {
			closeFn()
		}
	}
}

// session serves a CLI that asked for a whole session: it opens a stream to the hub's serve loop and, once open, the CLI's
// connection carries that session's bytes both ways until either side ends it. Nothing reached the hub's handlers unless the
// stream opened, so every earlier failure answers "unavailable" and the CLI goes through ssh.
func (r *Relay) session(ctx context.Context, c net.Conn, enc interface{ Encode(any) error }) {
	link, done := r.carry()
	if link == nil {
		_ = enc.Encode(message{T: "unavailable"})
		return
	}
	defer done()
	st, err := link.Open(ctx, sessionTarget)
	if err != nil {
		r.logf("session carrier: %v", err)
		_ = enc.Encode(message{T: "unavailable"})
		return
	}
	_ = c.SetDeadline(time.Time{})
	if enc.Encode(message{T: "go"}) != nil {
		_ = st.Close()
		return
	}
	_ = gateway.Relay(ctx, c, st)
}

// OpenSession asks a running watch's relay for a whole session with the hub. ok is false when it cannot give one (no watch,
// another hub, an older watch, no carrier, too busy): nothing reached the hub, and the caller goes through ssh. With ok, conn
// carries a fresh `gitsi serve --stdio` session, greeting first, without armor: no remote shell sits in between.
func OpenSession(ctx context.Context, dir, hub string) (conn net.Conn, ok bool) {
	ep, found := readEndpoint(dir, hub)
	if !found || !ep.Sessions {
		return nil, false
	}
	c, err := dialEndpoint(ctx, ep)
	if err != nil {
		return nil, false
	}
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	rd := bufio.NewReader(c)
	var m message
	if localauth.Send(rd, c, ep.Key, role, sessionRequest) != nil || localauth.ReadLine(rd, &m, 256) != nil || m.T != "go" || rd.Buffered() > 0 {
		c.Close()
		return nil, false
	}
	_ = c.SetDeadline(time.Time{})
	return c, true
}

func isSessionRequest(body []byte) bool { return bytes.Equal(body, sessionRequest) }
