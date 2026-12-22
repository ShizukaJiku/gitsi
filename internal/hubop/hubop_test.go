package hubop

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/fault"
)

// inProcess is a hub reached without ssh: it serves the command it receives with Serve, as `gitsi __hub` would.
type inProcess struct {
	ops     map[string]Handler
	command string
	sent    []byte
	stderr  string // extra stderr the hub writes first (a diagnostic)
	raw     *struct {
		code   int
		stdout string
	} // when set, the hub answers this instead of serving (an old hub)
}

func (h *inProcess) Call(ctx context.Context, command string, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	h.command = command
	h.sent, _ = io.ReadAll(stdin)
	io.WriteString(stderr, h.stderr)
	if h.raw != nil {
		io.WriteString(stdout, h.raw.stdout)
		return h.raw.code, nil
	}
	err := Serve(ctx, bytes.NewReader(h.sent), stdout, stderr, func(op string) (Handler, error) {
		if f, ok := h.ops[op]; ok {
			return f, nil
		}
		return nil, &Error{Code: CodeUnknownOp, Message: "no operation " + op}
	})
	if err != nil {
		return 1, nil
	}
	return 0, nil
}

const bin = "C:/Users/u/.gitsi/gitsi.exe"

// A result, its events and the hub's diagnostics each reach their place; text outside ASCII survives the trip escaped.
func TestCallRoundTrip(t *testing.T) {
	h := &inProcess{stderr: "a hub diagnostic\r\n", ops: map[string]Handler{
		"repo.list": func(_ context.Context, args json.RawMessage, emit func(Event)) (any, error) {
			var a struct{ Prefix string }
			if err := Args(args, &a); err != nil {
				return nil, err
			}
			emit(Event{Type: "progress", Message: "listing " + a.Prefix})
			return []string{a.Prefix + "app", "año-📦"}, nil
		},
	}}
	var names []string
	var events []Event
	var diags []string
	err := Call(context.Background(), h, bin, "repo.list", map[string]string{"prefix": "ñ-"}, &names,
		func(e Event) { events = append(events, e) }, func(l string) { diags = append(diags, l) })
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(names, ",") != "ñ-app,año-📦" || len(events) != 1 || events[0].Message != "listing ñ-" {
		t.Fatalf("%q %+v", names, events)
	}
	if len(diags) != 1 || diags[0] != "a hub diagnostic" {
		t.Fatalf("%q", diags)
	}
	if h.command != "& '"+bin+"' __hub" {
		t.Fatalf("nothing of the request goes on the command line: %q", h.command)
	}
	for _, c := range h.sent {
		if c >= 0x80 {
			t.Fatalf("the request must be ASCII: %s", h.sent)
		}
	}
	var req Request
	if json.Unmarshal(h.sent, &req) != nil || req.V != Version || req.Op != "repo.list" || strings.Contains(string(h.sent), `"id"`) { // the hub reads no id
		t.Fatalf("%s", h.sent)
	}
}

// A hub failure keeps its category: the edge's exit code and advice are the same as if it had failed itself.
func TestCallRebuildsTheHubsFaultAndCodes(t *testing.T) {
	h := &inProcess{ops: map[string]Handler{
		"off": func(context.Context, json.RawMessage, func(Event)) (any, error) {
			return nil, fault.New(fault.FeatureOff, "jobs are disabled", "gitsi policy set jobs on")
		},
		"plain": func(context.Context, json.RawMessage, func(Event)) (any, error) { return nil, errors.New("disk full") },
	}}
	err := Call(context.Background(), h, bin, "off", nil, nil, nil, nil)
	fe, ok := fault.As(err)
	if !ok || fe.Kind != fault.FeatureOff || fe.Hint != "gitsi policy set jobs on" || !strings.Contains(err.Error(), "jobs are disabled") {
		t.Fatalf("%#v", err)
	}
	// a hub without the operation (an older 2.0) needs the same gitsi: exit 14 and the action, as when it lacks __hub
	if fe, ok := fault.As(Call(context.Background(), h, bin, "missing", nil, nil, nil, nil)); !ok || fe.Kind != fault.HubBinary ||
		!strings.Contains(fe.Hint, "update -publish") || strings.Count(fault.Format(fe), "no operation") != 1 {
		t.Fatalf("%#v", fe)
	}
	if Unanswered(Call(context.Background(), h, bin, "plain", nil, nil, nil, nil)) {
		t.Fatal("an answered failure is not unanswered")
	}
	for op, code := range map[string]string{"plain": CodeFailed, "missing": CodeUnknownOp} {
		var he *Error
		if err := Call(context.Background(), h, bin, op, nil, nil, nil, nil); !errors.As(err, &he) || he.Code != code ||
			!strings.HasPrefix(he.Message, "the hub answered: ") {
			t.Fatalf("%s: %#v", op, err)
		}
	}
	if err := Call(context.Background(), h, "C:/x'; rm", "plain", nil, nil, nil, nil); err == nil || h.command == "& 'C:/x'; rm' __hub" {
		t.Fatalf("an unsafe binary path must be refused before ssh: %v", err)
	}
}

// A hub that does not keep to the contract (a 1.x gitsi without __hub) gets a clear error that names the fix.
func TestCallExplainsAHubWithoutTheContract(t *testing.T) {
	h := &inProcess{stderr: "unknown command: __hub\n", raw: &struct {
		code   int
		stdout string
	}{2, ""}}
	err := Call(context.Background(), h, bin, "repo.list", nil, nil, nil, nil)
	fe, ok := fault.As(err)
	if !ok || fe.Kind != fault.HubBinary || !strings.Contains(fe.Hint, "update -publish") || !strings.Contains(fe.Err.Error(), "unknown command: __hub") {
		t.Fatalf("%#v", err)
	}
}

func TestCallRefusesAnotherEnvelopeVersion(t *testing.T) {
	h := &inProcess{raw: &struct {
		code   int
		stdout string
	}{0, `{"v":2,"ok":true,"result":["app"]}` + "\n"}}
	var names []string
	fe, ok := fault.As(Call(context.Background(), h, bin, "repo.list", nil, &names, nil, nil))
	if !ok || fe.Kind != fault.HubBinary || !strings.Contains(fe.Hint, "update -publish") || names != nil {
		t.Fatalf("%#v %v", fe, names)
	}
}

// A connection that broke mid-call is not an outdated hub: ssh's 255 says the network, and a cancelled call says it stopped.
func TestCallWithoutAnswerTellsTheConnectionFromAnOldHub(t *testing.T) {
	h := &inProcess{stderr: "client_loop: send disconnect: Connection reset\n", raw: &struct {
		code   int
		stdout string
	}{255, ""}}
	err := Call(context.Background(), h, bin, "devstack.up", nil, nil, nil, nil)
	if fe, ok := fault.As(err); !ok || fe.Kind == fault.HubBinary || !strings.Contains(err.Error(), "connection") || !Unanswered(err) {
		t.Fatalf("%#v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	h.raw.code = 1
	if err := Call(ctx, h, bin, "devstack.up", nil, nil, nil, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("%v", err)
	}
}

// What the hub refuses before running anything: another envelope version, invalid JSON, too large a request.
func TestServeRefusesBadRequests(t *testing.T) {
	never := func(string) (Handler, error) { t.Fatal("no operation may run"); return nil, nil }
	for name, tc := range map[string]struct{ in, code string }{
		"version": {`{"v":2,"op":"x"}`, CodeVersion},
		"json":    {`{"v":1,`, CodeInvalid},
		"size":    {`{"v":1,"op":"` + strings.Repeat("a", MaxRequest) + `"}`, CodeInvalid},
	} {
		var out bytes.Buffer
		if err := Serve(context.Background(), strings.NewReader(tc.in), &out, io.Discard, never); err != nil {
			t.Fatal(err)
		}
		var r Response
		if json.Unmarshal(out.Bytes(), &r) != nil || r.V != Version || r.OK || r.Error == nil || r.Error.Code != tc.code {
			t.Fatalf("%s: %s", name, out.String())
		}
	}
}

type linuxHub struct{ *inProcess }

func (linuxHub) RemoteOS() string { return "linux" }

// The command that runs __hub is the hub shell's: PowerShell's call operator on Windows, plain sh elsewhere.
func TestCallInvokesTheHubsShell(t *testing.T) {
	h := &inProcess{ops: map[string]Handler{"x.y": func(context.Context, json.RawMessage, func(Event)) (any, error) { return nil, nil }}}
	if err := Call(context.Background(), h, bin, "x.y", nil, nil, nil, nil); err != nil || h.command != "& '"+bin+"' __hub" {
		t.Fatalf("%v %q", err, h.command)
	}
	if err := Call(context.Background(), linuxHub{h}, "/home/u/.gitsi/gitsi", "x.y", nil, nil, nil, nil); err != nil || h.command != "'/home/u/.gitsi/gitsi' __hub" {
		t.Fatalf("%v %q", err, h.command)
	}
}

// Whatever the edge writes on stdin, the hub answers one valid response line and never panics.
func FuzzServe(f *testing.F) {
	f.Add([]byte(`{"v":1,"op":"x.echo","args":{"n":1}}`))
	f.Add([]byte(`{"v":2}`))
	f.Add([]byte(`not json`))
	f.Fuzz(func(t *testing.T, data []byte) {
		var out bytes.Buffer
		lookup := func(string) (Handler, error) {
			return func(_ context.Context, args json.RawMessage, _ func(Event)) (any, error) { return args, nil }, nil
		}
		if err := Serve(context.Background(), bytes.NewReader(data), &out, io.Discard, lookup); err != nil {
			t.Fatal(err)
		}
		var r Response
		if json.Unmarshal(bytes.TrimSpace(out.Bytes()), &r) != nil || r.V != Version {
			t.Fatalf("not a response: %q", out.String())
		}
	})
}
