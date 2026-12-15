package gateway

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net"
	"sync"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/proto"
)

const (
	chunkSize = 32 << 10
	// window is how many bytes a stream may have in flight. The reader grants them back as it delivers them, so one slow
	// connection cannot stall the others sharing the session, nor grow memory without bound.
	window = 8 * chunkSize
)

var errStreamClosed = errors.New("gateway stream closed by the other side")

// mux carries the control messages and every TCP stream of an edge over its single SSH session.
type mux struct {
	wire    io.ReadWriter
	writing sync.Mutex
	mu      sync.Mutex
	streams map[uint32]*stream
	last    uint32
	done    bool
}

func newMux(wire io.ReadWriter) *mux { return &mux{wire: wire, streams: map[uint32]*stream{}} }

func (m *mux) send(msg message) error {
	m.writing.Lock()
	defer m.writing.Unlock()
	return write(m.wire, msg)
}

func (m *mux) frame(kind proto.Kind, id uint32, data []byte) error {
	var hdr [4]byte
	binary.BigEndian.PutUint32(hdr[:], id)
	m.writing.Lock()
	defer m.writing.Unlock()
	return proto.WriteFrame(m.wire, proto.Frame{Kind: kind, Payload: append(hdr[:], data...)})
}

// dial opens a stream for request and waits for the other side's answer.
func (m *mux) dial(ctx context.Context, request openRequest) (*stream, error) {
	s := m.open()
	err := m.send(message{Type: "open", Stream: s.id, Open: &request})
	if err == nil {
		select {
		case err = <-s.opened:
		case <-ctx.Done():
			err = ctx.Err()
		}
	}
	if err != nil {
		_ = s.Close()
		return nil, err
	}
	return s, nil
}

// answered hands the other side's answer to the dial that waits for it. It reports whether msg was one.
func (m *mux) answered(msg message) bool {
	if msg.Type != "opened" && msg.Type != "failed" {
		return false
	}
	if s := m.find(msg.Stream); s != nil {
		var err error
		if msg.Type == "failed" {
			reason := msg.Failure
			if reason == "" {
				reason = "the edge refused the destination or could not connect"
			}
			err = &Refused{reason}
		}
		s.answer(err)
	}
	return true
}

// open allocates the next stream. Only one side of a session opens streams, so identifiers cannot collide.
func (m *mux) open() *stream {
	m.mu.Lock()
	m.last++
	id := m.last
	m.mu.Unlock()
	return m.add(id)
}

func (m *mux) add(id uint32) *stream {
	s := &stream{mux: m, id: id, credit: window, opened: make(chan error, 1)}
	s.changed.L = &s.mu
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.done {
		s.reset()
	} else {
		m.streams[id] = s
	}
	return s
}

func (m *mux) find(id uint32) *stream {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.streams[id]
}

func (m *mux) remove(id uint32) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.streams, id)
}

// run reads the session until it fails, then closes every stream. It never writes: both sides reading at once cannot deadlock.
// alive is called for each frame, and control for each message that is not about flow control.
func (m *mux) run(alive func(), control func(message) error) error {
	defer func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		m.done = true
		for _, s := range m.streams {
			s.reset()
		}
		clear(m.streams)
	}()
	for {
		f, err := proto.ReadFrame(m.wire)
		if err != nil {
			return err
		}
		alive()
		switch {
		case f.Kind == proto.KindGateway && len(f.Payload) <= 512<<10:
			var msg message
			if err := json.Unmarshal(f.Payload, &msg); err != nil {
				return err
			}
			if msg.Type == "window" {
				if s := m.find(msg.Stream); s != nil {
					s.grant(msg.Bytes)
				}
			} else if err := control(msg); err != nil {
				return err
			}
		case f.Kind == proto.KindGatewayData && len(f.Payload) >= 4 && len(f.Payload) <= 4+chunkSize:
			if s := m.find(binary.BigEndian.Uint32(f.Payload)); s != nil {
				if err := s.receive(f.Payload[4:]); err != nil {
					return err
				}
			}
		case f.Kind == proto.KindGatewayClose && len(f.Payload) == 4:
			id := binary.BigEndian.Uint32(f.Payload)
			if s := m.find(id); s != nil {
				m.remove(id)
				s.reset()
			}
		default:
			return errors.New("unexpected gateway frame")
		}
	}
}

// stream is one TCP connection inside the session, with the half-close of a TCP socket.
type stream struct {
	mux     *mux
	id      uint32
	opened  chan error // the edge's answer to the hub's request
	mu      sync.Mutex
	changed sync.Cond
	buffer  []byte
	credit  int
	eof     bool // the other side finished writing
	gone    bool // the other side discarded the stream, or the session ended
	closed  bool // this side discarded it

	sent, received int64     // data bytes, for connection list
	lastData       time.Time // when data last moved either way
	waiting        bool      // a Write waits for credit
}

// flowState explains a stalled transfer: how much moved, when data last moved, and which side stopped reading.
type flowState struct {
	Sent     int64     `json:"sent_bytes"`
	Received int64     `json:"received_bytes"`
	Credit   int       `json:"credit_bytes"`   // what this side may still send before the other side grants more
	Buffered int       `json:"buffered_bytes"` // received and not yet read by this side's consumer
	LastData time.Time `json:"last_data,omitzero"`
	Stalled  string    `json:"stalled,omitempty"`
}

func (s *stream) flow() flowState {
	s.mu.Lock()
	defer s.mu.Unlock()
	f := flowState{Sent: s.sent, Received: s.received, Credit: s.credit, Buffered: len(s.buffer), LastData: s.lastData}
	switch {
	case s.waiting && s.credit == 0:
		f.Stalled = "the other side stopped reading: no credit left to send"
	case len(s.buffer) >= window:
		f.Stalled = "this side's consumer stopped reading: the window is full"
	}
	return f
}

func (s *stream) Read(p []byte) (int, error) {
	s.mu.Lock()
	for len(s.buffer) == 0 && !s.eof && !s.gone && !s.closed {
		s.changed.Wait()
	}
	if s.closed {
		s.mu.Unlock()
		return 0, net.ErrClosed
	}
	if len(s.buffer) == 0 {
		eof := s.eof
		s.mu.Unlock()
		if eof {
			return 0, io.EOF
		}
		return 0, errStreamClosed
	}
	n := copy(p, s.buffer)
	s.buffer = s.buffer[n:]
	gone := s.gone
	s.mu.Unlock()
	if !gone {
		// A failed grant means the session is ending, which the next Read reports.
		_ = s.mux.send(message{Type: "window", Stream: s.id, Bytes: n})
	}
	return n, nil
}

func (s *stream) Write(p []byte) (int, error) {
	total := 0
	for len(p) > 0 {
		s.mu.Lock()
		for s.credit == 0 && !s.gone && !s.closed {
			s.waiting = true
			s.changed.Wait()
		}
		s.waiting = false
		if s.gone || s.closed {
			s.mu.Unlock()
			return total, errStreamClosed
		}
		n := min(len(p), s.credit, chunkSize)
		s.credit -= n
		s.mu.Unlock()
		if err := s.mux.frame(proto.KindGatewayData, s.id, p[:n]); err != nil {
			return total, err
		}
		s.mu.Lock()
		s.sent += int64(n)
		s.lastData = time.Now()
		s.mu.Unlock()
		total, p = total+n, p[n:]
	}
	return total, nil
}

// CloseWrite tells the other side that no more data follows; it can still send.
func (s *stream) CloseWrite() error { return s.mux.frame(proto.KindGatewayData, s.id, nil) }

// Close discards the stream. What was already sent still reaches the other side.
func (s *stream) Close() error {
	s.mu.Lock()
	done := s.closed || s.gone
	s.closed = true
	s.changed.Broadcast()
	s.mu.Unlock()
	if done {
		return nil
	}
	s.mux.remove(s.id)
	return s.mux.frame(proto.KindGatewayClose, s.id, nil)
}

func (s *stream) receive(data []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.buffer)+len(data) > window {
		return errors.New("gateway stream exceeded its window")
	}
	if len(data) == 0 {
		s.eof = true
	} else {
		s.received += int64(len(data))
		s.lastData = time.Now()
	}
	s.buffer = append(s.buffer, data...)
	s.changed.Broadcast()
	return nil
}

func (s *stream) grant(n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if n > 0 && n <= window-s.credit {
		s.credit += n
		s.changed.Broadcast()
	}
}

func (s *stream) answer(err error) {
	select {
	case s.opened <- err:
	default:
	}
}

func (s *stream) reset() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.gone = true
	s.changed.Broadcast()
	s.answer(errStreamClosed)
}
