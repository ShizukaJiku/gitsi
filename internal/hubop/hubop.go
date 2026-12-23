// Package hubop is the envelope of the operations an edge asks the hub for with `gitsi __hub` (docs/HUB-OPS.md): the request
// read from stdin, the response written to stdout and the events written to stderr. It knows no operation: the hub's __hub
// command gives Serve the ones the modules declare, and the edge's commands name them in Call.
package hubop

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/ShizukaJiku/gitsi/internal/fault"
	"github.com/ShizukaJiku/gitsi/internal/safe"
	"github.com/ShizukaJiku/gitsi/internal/transport"
)

// Version is the envelope's version (the request's "v").
const Version = 1

// InfoKey is the greeting key where a hub announces the Version it serves; a hub without it predates __hub (gitsi 1.x).
const InfoKey = "hub-ops"

// MaxRequest bounds what the hub reads from stdin.
const MaxRequest = 1 << 20

// eventPrefix starts each event line on stderr; "1" is the event format's version.
const eventPrefix = "gitsi-event 1 "

// Error codes (docs/HUB-OPS.md).
const (
	CodeVersion   = "version"
	CodeUnknownOp = "unknown-op"
	CodeInvalid   = "invalid-args"
	CodeForbidden = "forbidden"
	CodeFailed    = "failed"
)

// Request is what the edge writes to the hub's stdin.
type Request struct {
	V    int             `json:"v"`
	Op   string          `json:"op"`
	Args json.RawMessage `json:"args,omitempty"`
}

// Response is what the hub writes to its stdout.
type Response struct {
	V      int             `json:"v"`
	OK     bool            `json:"ok"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *Error          `json:"error,omitempty"`
}

// Error is a failure the hub reports. Exit, when set, is the fault category's exit code, so the edge rebuilds it.
type Error struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Hint    string `json:"hint,omitempty"`
	Exit    int    `json:"exit,omitempty"`
	// Moved comes from a machine that is no longer the hub and knows which one is (machines.Mandate).
	Moved json.RawMessage `json:"moved,omitempty"`
}

func (e *Error) Error() string { return e.Message }

// Event is a progress report an operation writes while it runs.
type Event struct {
	Type    string `json:"type"`
	Message string `json:"message,omitempty"`
}

// Handler runs one operation with its raw arguments; emit reports progress.
type Handler func(ctx context.Context, args json.RawMessage, emit func(Event)) (any, error)

// Lookup finds an operation. It returns an *Error (unknown-op, forbidden) when the operation cannot run here.
type Lookup func(op string) (Handler, error)

// Args decodes an operation's arguments into v; absent arguments leave v as it is. A failure is an invalid-args error.
func Args(raw json.RawMessage, v any) error {
	if len(raw) == 0 {
		return nil
	}
	if err := json.Unmarshal(raw, v); err != nil {
		return &Error{Code: CodeInvalid, Message: "invalid arguments: " + err.Error()}
	}
	return nil
}

// Serve answers one request read from in. It returns an error only when it could not write the response.
func Serve(ctx context.Context, in io.Reader, out, stderr io.Writer, lookup Lookup) error {
	resp := handle(ctx, in, stderr, lookup)
	resp.V = Version
	b, err := Marshal(resp)
	if err != nil {
		b, _ = Marshal(Response{V: Version, Error: &Error{Code: CodeFailed, Message: "the result could not be encoded: " + err.Error()}})
	}
	_, err = out.Write(append(b, '\n'))
	return err
}

func handle(ctx context.Context, in io.Reader, stderr io.Writer, lookup Lookup) Response {
	raw, err := io.ReadAll(io.LimitReader(in, MaxRequest+1))
	if err != nil {
		return failed(&Error{Code: CodeInvalid, Message: "could not read the request: " + err.Error()})
	}
	if len(raw) > MaxRequest {
		return failed(&Error{Code: CodeInvalid, Message: "the request is larger than 1 MiB"})
	}
	var req Request
	if err := json.Unmarshal(raw, &req); err != nil {
		return failed(&Error{Code: CodeInvalid, Message: "the request is not valid JSON: " + err.Error()})
	}
	if req.V != Version {
		return failed(&Error{Code: CodeVersion, Message: fmt.Sprintf("this hub speaks version %d of the hub operations and the edge sent %d", Version, req.V),
			Hint: "publish the same gitsi on both machines (on the hub: gitsi update -publish; on the edge: gitsi update)"})
	}
	h, err := lookup(req.Op)
	if err != nil {
		return failed(asError(err, CodeUnknownOp))
	}
	var mu sync.Mutex // an operation may report from several goroutines
	emit := func(e Event) {
		mu.Lock()
		defer mu.Unlock()
		if b, err := Marshal(e); err == nil {
			fmt.Fprintf(stderr, "%s%s\n", eventPrefix, b)
		}
	}
	result, err := h(ctx, req.Args, emit)
	if err != nil {
		return failed(asError(err, CodeFailed))
	}
	b, err := Marshal(result)
	if err != nil {
		return failed(&Error{Code: CodeFailed, Message: "the result could not be encoded: " + err.Error()})
	}
	return Response{OK: true, Result: b}
}

func failed(e *Error) Response { return Response{Error: e} }

// asError keeps an *Error as it is and turns any other error into one with code, carrying a fault's category and advice.
func asError(err error, code string) *Error {
	var he *Error
	if errors.As(err, &he) {
		return he
	}
	e := &Error{Code: code, Message: err.Error()}
	if fe, ok := fault.As(err); ok {
		e.Hint = fe.Hint
		if fe.Kind != fault.Other {
			e.Exit = fe.Kind.ExitCode()
		}
	}
	return e
}

// Marshal is json.Marshal with every non-ASCII character escaped: the hub's shell may re-encode text, never \u escapes.
func Marshal(v any) ([]byte, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	out := make([]byte, 0, len(b))
	for i := 0; i < len(b); {
		r, size := utf8.DecodeRune(b[i:])
		switch {
		case r < utf8.RuneSelf:
			out = append(out, b[i])
		case r > 0xFFFF:
			hi, lo := utf16.EncodeRune(r)
			out = fmt.Appendf(out, `\u%04x\u%04x`, hi, lo)
		default:
			out = fmt.Appendf(out, `\u%04x`, r) // json.Marshal writes non-ASCII only inside strings, where this escape means the same
		}
		i += size
	}
	return out, nil
}

// Call asks the hub to run op through `<binary> __hub` and decodes its result into result (nil: discarded). onEvent receives
// the operation's events and diag the hub's other stderr lines; either may be nil.
func Call(ctx context.Context, c transport.Caller, binary, op string, args, result any, onEvent func(Event), diag func(string)) error {
	if err := safe.Path("hub binary", binary); err != nil {
		return err
	}
	req := Request{V: Version, Op: op}
	if args != nil {
		a, err := Marshal(args)
		if err != nil {
			return err
		}
		req.Args = a
	}
	body, err := Marshal(req)
	if err != nil {
		return err
	}
	var stdout bytes.Buffer
	lines := &stderrLines{onEvent: onEvent, diag: diag}
	// the path is validated and quoted, and nothing from the request reaches the command line
	code, err := c.Call(ctx, transport.Invoke(transport.OSOf(c), binary, "__hub"), bytes.NewReader(body), &stdout, lines)
	lines.flush()
	if err != nil {
		return unanswered{err} // ssh failed: the request may or may not have run
	}
	var resp Response
	if json.Unmarshal(bytes.TrimSpace(stdout.Bytes()), &resp) != nil || resp.V == 0 {
		if cerr := ctx.Err(); cerr != nil {
			return unanswered{fmt.Errorf("the %s operation was stopped before the hub answered: %w", op, cerr)}
		}
		return unanswered{notAnswered(op, code, lines.tail())}
	}
	if resp.V != Version {
		return &fault.Error{Kind: fault.HubBinary, Err: fmt.Errorf("the hub answered %s with envelope version %d, this gitsi speaks %d", op, resp.V, Version),
			Hint: "publish the same gitsi on both machines (on the hub: gitsi update -publish; on the edge: gitsi update)"}
	}
	if !resp.OK {
		return answeredError(resp.Error)
	}
	if result != nil && len(resp.Result) > 0 {
		if err := json.Unmarshal(resp.Result, result); err != nil {
			return fmt.Errorf("the hub's answer to %s does not match this gitsi (%w): publish the same gitsi on both machines", op, err)
		}
	}
	return nil
}

// answeredError is the error the hub answered, with its category and the action it suggests, so the edge shows them and exits
// with the category's code. A hub that lacks the operation or the envelope's version needs the same gitsi as this edge.
func answeredError(e *Error) error {
	if e == nil {
		e = &Error{Code: CodeFailed, Message: "it failed without saying why"}
	}
	kind, hint := fault.KindOf(e.Exit), e.Hint
	if e.Exit == 0 {
		kind = fault.Other
		if e.Code == CodeUnknownOp || e.Code == CodeVersion {
			kind = fault.HubBinary
		}
	}
	if hint == "" && kind == fault.HubBinary {
		hint = "publish the same gitsi on both machines: on the hub, gitsi update -publish"
	}
	// the hub's error stays the cause (its code: errors.As), and gives the message; Msg stays empty so it is not repeated
	e.Message = "the hub answered: " + e.Message
	return &fault.Error{Kind: kind, Hint: hint, Err: e}
}

// unanswered marks a call that was sent but got no answer: the edge cannot know whether the operation ran.
type unanswered struct{ error }

func (u unanswered) Unwrap() error { return u.error }

// Unanswered says whether err is a call that was sent and got no answer (not an answered failure, nor one that stopped before
// anything was sent): the operation may have run on the hub.
func Unanswered(err error) bool {
	var u unanswered
	return errors.As(err, &u)
}

// notAnswered explains a call without an answer: the connection ended (ssh's own exit code 255), or the hub did not keep to the
// contract (an older gitsi without __hub, or none at all).
func notAnswered(op string, code int, tail string) error {
	if fe := fault.Classify(tail, fault.Where{}); fe != nil && fe.Kind == fault.HubBinary {
		return fe
	}
	if code == 255 { // ssh's, not the hub's: the hub's gitsi may have answered nothing because the connection broke
		e := fault.New(fault.Unreachable, fmt.Sprintf("the connection to the hub ended before it answered the %s operation", op),
			"check the network to the hub (gitsi check), then run the command again")
		if tail != "" {
			e.Err = errors.New(tail)
		}
		return e
	}
	e := fault.New(fault.HubBinary, fmt.Sprintf("the hub did not answer the %s operation (exit code %d): its gitsi is older than this edge's or could not start", op, code),
		"publish the same gitsi on both machines: on the hub, gitsi update -publish")
	if tail != "" {
		e.Err = errors.New(tail)
	}
	return e
}

// stderrLines splits the hub's stderr into events and diagnostics, and keeps the last diagnostics for an error.
type stderrLines struct {
	onEvent func(Event)
	diag    func(string)
	partial []byte
	last    []string
}

func (s *stderrLines) Write(p []byte) (int, error) {
	s.partial = append(s.partial, p...)
	for {
		i := bytes.IndexByte(s.partial, '\n')
		if i < 0 {
			return len(p), nil
		}
		s.line(string(s.partial[:i]))
		s.partial = s.partial[i+1:]
	}
}

func (s *stderrLines) flush() {
	if len(s.partial) > 0 {
		s.line(string(s.partial))
		s.partial = nil
	}
}

func (s *stderrLines) line(l string) {
	l = strings.TrimRight(l, "\r")
	if rest, ok := strings.CutPrefix(l, eventPrefix); ok {
		var e Event
		if json.Unmarshal([]byte(rest), &e) == nil {
			if s.onEvent != nil {
				s.onEvent(e)
			}
			return
		}
	}
	if strings.TrimSpace(l) == "" {
		return
	}
	if s.diag != nil {
		s.diag(l)
	}
	if s.last = append(s.last, l); len(s.last) > 5 {
		s.last = s.last[1:]
	}
}

func (s *stderrLines) tail() string { return strings.Join(s.last, " | ") }
