package opsrelay

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"

	"github.com/ShizukaJiku/gitsi/internal/hubop"
	"github.com/ShizukaJiku/gitsi/internal/proto"
)

// Router is the hub's side: a hub.Router and hub.SessionHandler that serves operations for the rest of the session. Lookup is the
// one `gitsi __hub` uses (role check included), so an operation has one gate whatever way it arrives.
type Router struct {
	Lookup hubop.Lookup
	// Stale, optional, says the hub changed since this serve loop started, as Carrier.Stale: the session answers new operations
	// with "busy" (they go through ssh, to the new gitsi) and the edge ends it once the running ones do, to open another. The hub
	// never ends it: an operation on its way would get no answer. An edge of 4.0.0 does not end it either, and goes on through ssh.
	Stale func() bool
}

// Handles implements hub.Router.
func (Router) Handles(k proto.Kind) bool { return k == proto.KindOp || k == proto.KindOpCancel }

// Handle implements hub.Handler: operations only make sense inside the session KindOp opens.
func (Router) Handle(context.Context, proto.Frame, io.Writer) error {
	return errors.New("an operation frame outside an operations session")
}

// TakesOver implements hub.SessionHandler.
func (Router) TakesOver(k proto.Kind) bool { return k == proto.KindOp }

// HandleSession implements hub.SessionHandler: it runs up to maxConcurrent operations at once, each with the output of its own
// hubop.Serve, until the edge closes the session; the operations still running are then cancelled and waited for.
func (r Router) HandleSession(ctx context.Context, first proto.Frame, in io.Reader, out io.Writer) error {
	ctx, stop := context.WithCancel(ctx)
	var (
		wmu     sync.Mutex // one frame at a time on out
		mu      sync.Mutex
		running = map[uint32]context.CancelFunc{}
		wg      sync.WaitGroup
		slots   = make(chan struct{}, maxConcurrent)
		stale   bool
	)
	defer func() { stop(); wg.Wait() }()
	send := func(o outFrame) {
		wmu.Lock()
		defer wmu.Unlock()
		_ = proto.WriteJSON(out, proto.KindOpOut, o)
	}
	handle := func(f proto.Frame) error {
		switch f.Kind {
		case proto.KindOp:
			var op opFrame
			if err := json.Unmarshal(f.Payload, &op); err != nil || len(op.Body) > hubop.MaxRequest {
				return errors.New("invalid operation frame")
			}
			stale = stale || r.Stale != nil && r.Stale()
			if stale {
				send(outFrame{S: op.S, Done: true, Busy: true, Retire: true})
				return nil
			}
			mu.Lock()
			if _, dup := running[op.S]; dup {
				mu.Unlock()
				return fmt.Errorf("operation stream %d is already running", op.S)
			}
			select {
			case slots <- struct{}{}:
			default:
				mu.Unlock()
				send(outFrame{S: op.S, Done: true, Busy: true})
				return nil
			}
			octx, cancel := context.WithCancel(ctx)
			running[op.S] = cancel
			mu.Unlock()
			wg.Add(1)
			go func() {
				defer wg.Done()
				r.run(octx, op, send)
				mu.Lock()
				delete(running, op.S)
				mu.Unlock()
				cancel()
				<-slots
			}()
		case proto.KindOpCancel:
			var c cancelFrame
			if json.Unmarshal(f.Payload, &c) == nil {
				mu.Lock()
				if cancel := running[c.S]; cancel != nil {
					cancel()
				}
				mu.Unlock()
			}
		default:
			return fmt.Errorf("unexpected frame %d in an operations session", f.Kind)
		}
		return nil
	}
	if err := handle(first); err != nil {
		return err
	}
	for {
		f, err := proto.ReadFrame(in)
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		if err := handle(f); err != nil {
			return err
		}
	}
}

// run is `gitsi __hub` without the process: the same envelope in, the same response and events out.
func (r Router) run(ctx context.Context, op opFrame, send func(outFrame)) {
	var stdout limited
	events := writerFunc(func(p []byte) (int, error) {
		send(outFrame{S: op.S, Err: append([]byte(nil), p...)})
		return len(p), nil
	})
	if err := hubop.Serve(ctx, bytes.NewReader(op.Body), &stdout, events, r.Lookup); err != nil || stdout.over {
		// too large for a frame: it ran, but this carrier cannot deliver the answer; Busy sends the edge to ssh, which can
		send(outFrame{S: op.S, Done: true, Busy: true})
		return
	}
	send(outFrame{S: op.S, Out: stdout.Bytes(), Done: true})
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

// limited is a buffer that stops keeping bytes past maxAnswer and remembers it.
type limited struct {
	bytes.Buffer
	over bool
}

func (l *limited) Write(p []byte) (int, error) {
	if l.Len()+len(p) > maxAnswer {
		l.over = true
		return 0, errors.New("answer too large")
	}
	return l.Buffer.Write(p)
}
