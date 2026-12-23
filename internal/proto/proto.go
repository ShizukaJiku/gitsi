// Package proto defines the frames of the hub<->edge protocol over the stdio of SSH.
//
// Frame: [version u8][kind u8][length u32 big-endian][payload]. The version lets the protocol evolve without breaking older
// clients. The channel is the stdin/stdout of `gitsi serve --stdio`: only frames travel on stdout (human messages go to stderr).
package proto

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

// Version of the protocol.
const Version uint8 = 1

// MaxPayload caps a frame's payload: a faulty or malicious peer cannot make us allocate memory without bound.
const MaxPayload = 8 << 20

// Kind identifies the frame type.
type Kind uint8

const (
	KindHello        Kind = iota + 1 // negotiation: version and capabilities
	KindError                        // human-readable error
	KindPutBegin                     // starts an item (metadata: kind, name, size, sha256)
	KindChunk                        // content block with its sha256 (resumable)
	KindPutEnd                       // end and verification
	KindList                         // list of mailbox items
	KindGetBegin                     // asks for an item (with an offset to resume)
	KindManifest                     // folder manifest (to send only the differences)
	KindOK                           // generic acknowledgement (optional payload)
	KindDelete                       // deletes a mailbox item (after receiving it)
	KindWatch                        // the edge subscribes to the hub's notices and says what it knows (watch)
	KindEvent                        // a notice from the hub (watch)
	KindPing                         // hub heartbeat during watch
	KindClip                         // a shared clipboard item's header, both ways inside a watch session (docs/CLIP.md)
	KindClipData                     // a block of that item's content, right after its header
	KindMirror                       // an edge's mirror report after a cycle (internal/mirror); the hub answers KindOK
	KindGateway                      // registration and control of the gateway session and its streams
	KindGatewayData                  // a stream identifier and its bytes; no bytes is a half-close
	KindGatewayClose                 // a stream identifier that the sender discards
	KindOp                           // the edge asks for one hub operation inside an ops session (internal/opsrelay)
	KindOpOut                        // the hub's output of one operation: stderr chunks, then the stdout with Done
	KindOpCancel                     // the edge gives up on an operation
	KindAgent                        // the edge opens an agent session (its greeting and the hub's answer); gateway streams follow
	KindSession                      // the edge turns a session into a carrier of whole sessions (internal/opsrelay); gateway streams follow
)

// Known reports whether the kind exists in this protocol version.
func (k Kind) Known() bool { return k >= KindHello && k <= KindSession }

// Frame is a complete frame.
type Frame struct {
	Kind    Kind
	Payload []byte
}

// ErrVersion means the other side speaks a different version.
var ErrVersion = errors.New("incompatible protocol version")

// WriteFrame writes a frame in one go (header and payload in a single Write).
func WriteFrame(w io.Writer, f Frame) error {
	if !f.Kind.Known() {
		return fmt.Errorf("unknown frame kind: %d", f.Kind)
	}
	if len(f.Payload) > MaxPayload {
		return fmt.Errorf("payload too large: %d > %d", len(f.Payload), MaxPayload)
	}
	buf := make([]byte, 6+len(f.Payload))
	buf[0], buf[1] = Version, byte(f.Kind)
	binary.BigEndian.PutUint32(buf[2:6], uint32(len(f.Payload)))
	copy(buf[6:], f.Payload)
	_, err := w.Write(buf)
	return err
}

// ReadFrame reads a frame. It returns io.EOF only when the channel was closed cleanly between frames.
func ReadFrame(r io.Reader) (Frame, error) {
	var h [6]byte
	if _, err := io.ReadFull(r, h[:]); err != nil {
		if errors.Is(err, io.ErrUnexpectedEOF) {
			return Frame{}, fmt.Errorf("channel cut in the middle of a header: %w", err)
		}
		return Frame{}, err // clean io.EOF
	}
	if h[0] != Version {
		return Frame{}, fmt.Errorf("%w: the other side uses %d, this side uses %d", ErrVersion, h[0], Version)
	}
	k := Kind(h[1])
	if !k.Known() {
		return Frame{}, fmt.Errorf("unknown frame kind: %d", h[1])
	}
	n := binary.BigEndian.Uint32(h[2:6])
	if n > MaxPayload {
		return Frame{}, fmt.Errorf("payload too large: %d > %d", n, MaxPayload)
	}
	p := make([]byte, n)
	if _, err := io.ReadFull(r, p); err != nil {
		return Frame{}, fmt.Errorf("channel cut in the middle of a payload: %w", err)
	}
	return Frame{Kind: k, Payload: p}, nil
}

// Hello is the payload of KindHello: each side announces its version, agent and capabilities.
type Hello struct {
	Version uint8    `json:"version"`
	Agent   string   `json:"agent"`
	Caps    []string `json:"caps,omitempty"`
	// Info is data the hub announces about itself (folder layout, version...). It is an open map: adding keys does not break a
	// client that does not know them (it ignores them), so the protocol Version does not need to change.
	Info map[string]string `json:"info,omitempty"`
	// Op identifies the edge's operation (one gitsi command), so what each side reports about it can be matched. With Verbose
	// the hub writes to its stderr what it did with each frame; the edge shows it with -v. Both are only sent by the edge.
	Op      string `json:"op,omitempty"`
	Verbose bool   `json:"verbose,omitempty"`
}

type opKey struct{}

type op struct {
	id      string
	verbose bool
}

// WithOp records in ctx the operation an edge command runs as (and whether it runs with -v), for the sessions it opens.
func WithOp(ctx context.Context, id string, verbose bool) context.Context {
	return context.WithValue(ctx, opKey{}, op{id, verbose})
}

// OpOf returns the operation WithOp recorded ("" when none).
func OpOf(ctx context.Context) (id string, verbose bool) {
	o, _ := ctx.Value(opKey{}).(op)
	return o.id, o.verbose
}

// ErrorPayload is the payload of KindError.
type ErrorPayload struct {
	Message string `json:"message"`
	// Moved comes from a machine that is no longer the hub and knows which one is (machines.Mandate); the edge follows it.
	Moved json.RawMessage `json:"moved,omitempty"`
}

// WriteJSON writes a frame with a JSON payload.
func WriteJSON(w io.Writer, k Kind, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return WriteFrame(w, Frame{Kind: k, Payload: b})
}

// WriteError writes an error frame.
func WriteError(w io.Writer, msg string) error {
	return WriteJSON(w, KindError, ErrorPayload{Message: msg})
}

// RemoteError is an error sent by the other side.
type RemoteError struct {
	Message string
	Moved   json.RawMessage // ErrorPayload.Moved
}

func (e *RemoteError) Error() string { return "the hub answered: " + e.Message }

// Expect reads a frame and requires the given kind; a KindError is returned as a *RemoteError.
func Expect(r io.Reader, k Kind) (Frame, error) {
	f, err := ReadFrame(r)
	if err != nil {
		return Frame{}, err
	}
	if f.Kind == KindError {
		var e ErrorPayload
		_ = json.Unmarshal(f.Payload, &e)
		return Frame{}, &RemoteError{Message: e.Message, Moved: e.Moved}
	}
	if f.Kind != k {
		return Frame{}, fmt.Errorf("expected frame %d and got %d", k, f.Kind)
	}
	return f, nil
}

// ClientHandshake runs on the edge: it sends its Hello and validates the hub's.
func ClientHandshake(rw io.ReadWriter, agent string, caps ...string) (Hello, error) {
	return ClientHello(rw, Hello{Agent: agent, Caps: caps})
}

// ClientHello is ClientHandshake with the whole Hello to send (its Version is set here).
func ClientHello(rw io.ReadWriter, mine Hello) (Hello, error) {
	mine.Version = Version
	if err := WriteJSON(rw, KindHello, mine); err != nil {
		return Hello{}, err
	}
	f, err := Expect(rw, KindHello)
	if err != nil {
		return Hello{}, err
	}
	var h Hello
	if err := json.Unmarshal(f.Payload, &h); err != nil {
		return Hello{}, fmt.Errorf("invalid hello: %w", err)
	}
	if h.Version != Version {
		return Hello{}, fmt.Errorf("%w: hub %d, edge %d", ErrVersion, h.Version, Version)
	}
	return h, nil
}
