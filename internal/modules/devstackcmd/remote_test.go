package devstackcmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/devstack"
	"github.com/ShizukaJiku/gitsi/internal/fault"
	"github.com/ShizukaJiku/gitsi/internal/hubop"
	"github.com/ShizukaJiku/gitsi/internal/layout"
	"github.com/ShizukaJiku/gitsi/internal/module"
	"github.com/ShizukaJiku/gitsi/internal/policy"
	"github.com/ShizukaJiku/gitsi/internal/transport"
)

// errDropped makes a fake operation lose its answer, as when ssh breaks while the hub runs it.
var errDropped = errors.New("connection dropped")

// hubFake is the hub behind a fake transport: it serves the devstack operations in process, as `gitsi __hub` would. ops
// replace the module's own; the others run for real on a hub environment.
type hubFake struct {
	ops   map[string]hubop.Handler
	calls []string
}

func (*hubFake) Run(context.Context, string) (transport.Result, error) {
	return transport.Result{}, errors.New("not used")
}
func (*hubFake) Stream(context.Context, string) (transport.Stream, error) {
	return nil, errors.New("not used")
}
func (*hubFake) Forward(context.Context, []transport.Forward) (transport.Tunnel, error) {
	return nil, errors.New("not used")
}

func (h *hubFake) Call(ctx context.Context, _ string, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	real := module.IndexHubOps(mod{}.HubOps())
	cfg := config.Default()
	cfg.Role = config.RoleHub
	hub := &module.Env{Config: cfg, Stdout: io.Discard, Stderr: io.Discard}
	dropped := false
	var out bytes.Buffer
	err := hubop.Serve(ctx, stdin, &out, stderr, func(name string) (hubop.Handler, error) {
		h.calls = append(h.calls, name)
		if run, ok := h.ops[name]; ok {
			return func(ctx context.Context, a json.RawMessage, emit func(hubop.Event)) (any, error) {
				v, err := run(ctx, a, emit)
				dropped = errors.Is(err, errDropped)
				return v, err
			}, nil
		}
		op, ok := real[name]
		if !ok {
			return nil, &hubop.Error{Code: hubop.CodeUnknownOp, Message: name}
		}
		return func(ctx context.Context, a json.RawMessage, emit func(hubop.Event)) (any, error) {
			return op.Run(ctx, hub, a, emit)
		}, nil
	})
	switch {
	case ctx.Err() != nil:
		return -1, ctx.Err() // ssh ends with the edge's command: no answer arrives
	case dropped:
		return 255, nil
	}
	_, werr := stdout.Write(out.Bytes())
	return 0, errors.Join(err, werr)
}

func edgeEnv(h *hubFake) (*module.Env, *bytes.Buffer, *bytes.Buffer) {
	var stdout, stderr bytes.Buffer
	cfg := config.Default()
	cfg.Policy.AllowExec = true
	return &module.Env{
		Stdout: &stdout, Stderr: &stderr, Config: cfg, Transport: h,
		LayoutFn: func(context.Context) (layout.Layout, error) { return layout.Layout{Binary: "C:/hub/gitsi.exe"}, nil },
		HubOps:   module.IndexHubOps(mod{}.HubOps()),
	}, &stdout, &stderr
}

func answer(v any) hubop.Handler {
	return func(context.Context, json.RawMessage, func(hubop.Event)) (any, error) { return v, nil }
}

// A hub reply omits empty fields, so decoding it over an earlier one would report the earlier failure again.
func TestRemoteReplyDoesNotInheritTheEarlierOne(t *testing.T) {
	env, _, _ := edgeEnv(&hubFake{ops: map[string]hubop.Handler{
		"devstack.recover": answer(devstack.State{Stage: "build", Failure: "boom", Restoration: "restored"}),
		"devstack.up":      answer(devstack.State{}),
	}})
	env.Quiet = true
	var state devstack.State
	for _, verb := range []string{"recover", "up"} {
		if err := remote(t.Context(), env, request{Verb: verb, Project: "shop", Environment: "local"}, &state); err != nil {
			t.Fatal(err)
		}
	}
	if state.Stage != "" || state.Failure != "" || state.Restoration != "" {
		t.Fatalf("stale: %q %q %q", state.Stage, state.Failure, state.Restoration)
	}
}

// Every verb the edge asks for is a hub operation that needs exec, as every devstack command reaching the hub always did.
func TestDevstackHubOpsNeedExec(t *testing.T) {
	ops := mod{}.HubOps()
	if len(ops) != len(hubVerbs)+1 { // the verbs plus prepare-debug
		t.Fatalf("%d ops for %d verbs", len(ops), len(hubVerbs))
	}
	for _, op := range ops {
		if op.Feature != policy.Exec || !strings.HasPrefix(op.Name, "devstack.") {
			t.Errorf("%s: feature %q", op.Name, op.Feature)
		}
	}
	env, _, _ := edgeEnv(&hubFake{})
	env.Config.Policy.AllowExec = false
	h := env.Transport.(*hubFake)
	if err := remote(t.Context(), env, request{Verb: "status", Project: "shop", Environment: "local"}, nil); err == nil || len(h.calls) != 0 {
		t.Fatalf("without exec the edge must not reach the hub: %v %v", err, h.calls)
	}
}

// The hub validates the request itself before it touches its workspace, whatever the edge sends; a valid status runs for real.
func TestHubValidatesTheDevstackRequest(t *testing.T) {
	home := t.TempDir()
	t.Setenv("GITSI_DEVSTACK_HOME", home)
	t.Setenv("DOCKER_CONFIG", t.TempDir()) // the session's Docker configuration is the hub process's own, not the test's
	env, _, _ := edgeEnv(&hubFake{})
	env.Quiet = true
	for name, r := range map[string]request{
		"project":     {Verb: "status", Project: "../shop", Environment: "local"},
		"upper":       {Verb: "status", Project: "Shop", Environment: "local"},
		"environment": {Verb: "status", Project: "shop", Environment: "local'; calc"},
		"proxy":       {Verb: "status", Project: "shop", Environment: "local", Proxy: "http://evil.example:80"},
		"bundle":      {Verb: "up", Project: "shop", Environment: "local", Item: "../../secret"},
		"both":        {Verb: "up", Project: "shop", Environment: "local", Item: "0123456789abcdef", Revision: "abc"},
	} {
		var he *hubop.Error
		if err := remote(t.Context(), env, r, nil); !errors.As(err, &he) || he.Code != hubop.CodeInvalid {
			t.Errorf("%s: %v", name, err)
		}
	}
	if entries, _ := os.ReadDir(home); len(entries) != 0 {
		t.Fatalf("an invalid request created %v", entries)
	}
	var state devstack.State
	state.Stage = "earlier"
	if err := remote(t.Context(), env, request{Verb: "status", Project: "shop", Environment: "local"}, &state); err != nil || state.Stage != "" || state.Applied != nil {
		t.Fatalf("%v %+v", err, state)
	}
}

// When up's answer is lost the edge asks the hub for its state instead of guessing or applying again, and the progress that
// arrived before the break is still shown.
func TestUpWithoutAnswerShowsTheHubsState(t *testing.T) {
	h := &hubFake{ops: map[string]hubop.Handler{
		"devstack.up": func(_ context.Context, _ json.RawMessage, emit func(hubop.Event)) (any, error) {
			emit(hubop.Event{Type: "progress", Message: "Devstack stage: build"})
			return nil, errDropped
		},
		"devstack.status": answer(devstack.State{InProgress: true, Stage: "build"}),
	}}
	env, stdout, stderr := edgeEnv(h)
	r := request{Verb: "up", Project: "shop", Environment: "local"}
	err := remote(t.Context(), env, r, &devstack.State{})
	if err == nil {
		t.Fatal("a lost answer is an error")
	}
	err = unansweredUp(t.Context(), env, r, err, false)
	if err == nil || !strings.Contains(err.Error(), "unfinished (stage build)") {
		t.Fatalf("%v", err)
	}
	if !slices.Equal(h.calls, []string{"devstack.up", "devstack.status"}) {
		t.Fatalf("calls %v: one up, then its state", h.calls)
	}
	if !strings.Contains(stderr.String(), "Devstack stage: build") || !strings.Contains(stdout.String(), "Stage: build") {
		t.Fatalf("stderr %q stdout %q", stderr, stdout)
	}
}

// An error the hub answered is up's outcome: there is nothing unknown to ask about.
func TestUpAnsweredErrorIsTheOutcome(t *testing.T) {
	// a plain failure and one with a category (its exit code travels): both are the hub's answer, so no status is asked
	for _, failure := range []error{errors.New("build orders failed"), fault.New(fault.Timeout, "build orders failed", "")} {
		h := &hubFake{ops: map[string]hubop.Handler{
			"devstack.up": func(_ context.Context, _ json.RawMessage, emit func(hubop.Event)) (any, error) {
				emit(hubop.Event{Type: "progress", Message: "Devstack stage: build"})
				return nil, failure
			},
		}}
		env, _, stderr := edgeEnv(h)
		r := request{Verb: "up", Project: "shop", Environment: "local"}
		err := unansweredUp(t.Context(), env, r, remote(t.Context(), env, r, &devstack.State{}), false)
		if err == nil || !strings.Contains(err.Error(), "build orders failed") || len(h.calls) != 1 {
			t.Fatalf("%v %v", err, h.calls)
		}
		if !strings.Contains(stderr.String(), "Devstack stage: build") {
			t.Fatalf("the progress before the failure must show: %q", stderr)
		}
	}
	// nothing reached the hub (the policy stopped it): that is the outcome, and the hub is not asked for its state either
	h := &hubFake{ops: map[string]hubop.Handler{}}
	env, _, _ := edgeEnv(h)
	env.Config.Policy.AllowExec = false
	r := request{Verb: "up", Project: "shop", Environment: "local"}
	if err := unansweredUp(t.Context(), env, r, remote(t.Context(), env, r, &devstack.State{}), false); err == nil ||
		!strings.Contains(err.Error(), "exec") || strings.Contains(err.Error(), "no answer") || len(h.calls) != 0 {
		t.Fatalf("%v %v", err, h.calls)
	}
}

// An up cancelled while the hub runs it says its change may be unfinished and how to see it; it asks nothing more of the hub.
func TestUpCancelledMidRun(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	h := &hubFake{ops: map[string]hubop.Handler{
		"devstack.up": func(ctx context.Context, _ json.RawMessage, emit func(hubop.Event)) (any, error) {
			emit(hubop.Event{Type: "progress", Message: "Devstack stage: build"})
			cancel()
			<-ctx.Done()
			return nil, ctx.Err()
		},
	}}
	env, _, stderr := edgeEnv(h)
	r := request{Verb: "up", Project: "shop", Environment: "local"}
	err := unansweredUp(ctx, env, r, remote(ctx, env, r, &devstack.State{}), false)
	if err == nil || !strings.Contains(err.Error(), "stopped before the hub answered") || len(h.calls) != 1 {
		t.Fatalf("%v %v", err, h.calls)
	}
	if !strings.Contains(stderr.String(), "Devstack stage: build") {
		t.Fatalf("the progress before the cancellation must show: %q", stderr)
	}
}
