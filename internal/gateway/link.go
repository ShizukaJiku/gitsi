package gateway

import (
	"context"
	"errors"
	"io"
	"sync"
)

// Link is a session between two gitsi that carries independent streams both ways, for features that need more than the gateway's
// own targets (the agent sessions). It adds nothing to the wire: the streams are the gateway's, with their flow control and
// half-close. Only one side opens streams; the other serves them.
type Link struct {
	mux   *mux
	close func()
}

// Refused is why the other side did not accept a stream. The session goes on.
type Refused struct{ Reason string }

func (r *Refused) Error() string { return r.Reason }

// LinkHandler serves one stream the other side opened toward target. It calls accept once it can serve it; an error returned
// before that refuses the stream with its text. The stream is closed when it returns, and ctx ends with the session.
type LinkHandler func(ctx context.Context, target string, accept func() (io.ReadWriteCloser, error)) error

// NewLink wraps an already negotiated session. closeWire interrupts its pending reads and writes when Serve is cancelled; nil
// leaves the session to end when the other side closes it.
func NewLink(wire io.ReadWriter, closeWire func()) *Link { return &Link{newMux(wire), closeWire} }

// Open asks the other side for a stream toward target. Serve must be running.
func (l *Link) Open(ctx context.Context, target string) (io.ReadWriteCloser, error) {
	ctx, cancel := context.WithTimeout(ctx, openTimeout)
	defer cancel()
	s, err := l.mux.dial(ctx, openRequest{ID: newID(), Target: target})
	if err != nil {
		return nil, err
	}
	return s, nil
}

// Serve carries the session until it ends, and returns once every handler has. With handle nil this side only opens streams.
func (l *Link) Serve(ctx context.Context, handle LinkHandler) error {
	ctx, cancel := context.WithCancel(ctx)
	if l.close != nil {
		defer context.AfterFunc(ctx, l.close)()
	}
	var workers sync.WaitGroup
	defer workers.Wait()
	defer cancel()
	slots := make(chan struct{}, maxStreams)
	err := l.mux.run(func() {}, func(msg message) error {
		if l.mux.answered(msg) {
			return nil
		}
		if msg.Type != "open" || msg.Open == nil || handle == nil {
			return errors.New("invalid message in the session")
		}
		s, target := l.mux.add(msg.Stream), msg.Open.Target
		// the answers are written outside this loop, which must never wait on the wire
		select {
		case slots <- struct{}{}:
			workers.Go(func() {
				defer func() { <-slots }()
				l.serve(ctx, s, target, handle)
			})
		default:
			workers.Go(func() { l.refuse(s, "too many connections at once") })
		}
		return nil
	})
	if errors.Is(err, io.EOF) || ctx.Err() != nil {
		return nil
	}
	return err
}

func (l *Link) serve(ctx context.Context, s *stream, target string, handle LinkHandler) {
	accepted := false
	err := handle(ctx, target, func() (io.ReadWriteCloser, error) {
		accepted = true
		return s, l.mux.send(message{Type: "opened", Stream: s.id})
	})
	if !accepted {
		reason := "the other side refused the connection"
		if err != nil {
			reason = err.Error()
		}
		l.refuse(s, reason)
		return
	}
	_ = s.Close()
}

func (l *Link) refuse(s *stream, reason string) {
	_ = l.mux.send(message{Type: "failed", Stream: s.id, Failure: reason})
	_ = s.Close()
}

// Relay copies both directions between two connections until both end, carrying each side's half-close to the other. It closes b.
func Relay(ctx context.Context, a, b io.ReadWriteCloser) error { return relayTCP(ctx, a, b) }
