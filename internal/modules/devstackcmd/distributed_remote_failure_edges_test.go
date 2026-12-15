package devstackcmd

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/devstack"
	"github.com/ShizukaJiku/gitsi/internal/hubop"
	"github.com/ShizukaJiku/gitsi/internal/mailbox"
)

func TestDistributedReturnsRemoteReadAndPreflightErrors(t *testing.T) {
	t.Setenv("GITSI_GATEWAY_DIR", t.TempDir())
	const revision = "0123456789abcdef"
	for _, tc := range []struct {
		verb string
		call string
	}{
		{verb: "routes", call: "devstack.routes"},
		{verb: "status", call: "devstack.status"},
		{verb: "plan", call: "devstack.plan"},
		// Up must stop if hub recovery is unavailable; it cannot safely begin a new operation.
		{verb: "up", call: "devstack.recover"},
	} {
		t.Run(tc.verb, func(t *testing.T) {
			want := errors.New("hub read failed")
			h := &hubFake{ops: map[string]hubop.Handler{
				tc.call: func(context.Context, json.RawMessage, func(hubop.Event)) (any, error) { return nil, want },
			}}
			env, _, _ := edgeEnv(h)
			env.Quiet = true
			err := (mod{}).distributed(t.Context(), env, tc.verb, "", revision,
				devstack.Engine{Env: "dev", Manifest: devstack.Manifest{Project: "shop"}}, nil, false, fixMode{}, false, false)
			if err == nil || !strings.Contains(err.Error(), want.Error()) {
				t.Fatalf("distributed %s error = %v", tc.verb, err)
			}
			if len(h.calls) != 1 || h.calls[0] != tc.call {
				t.Fatalf("hub calls = %v, want [%s]", h.calls, tc.call)
			}
		})
	}
}

func TestDistributedStopsWhenTheEdgeCannotResolveItsSelection(t *testing.T) {
	t.Setenv("GITSI_GATEWAY_DIR", t.TempDir())
	const revision = "0123456789abcdef"
	for _, verb := range []string{"doctor", "up"} {
		t.Run(verb, func(t *testing.T) {
			h := &hubFake{ops: map[string]hubop.Handler{
				"devstack.recover": answer(devstack.State{Stage: "idle"}),
			}}
			env, _, _ := edgeEnv(h)
			env.Quiet = true
			engine := devstack.Engine{Env: "dev", Manifest: devstack.Manifest{
				Project: "shop", Environments: map[string]devstack.Environment{"dev": {}},
				Components: map[string]devstack.Component{"api": {Kind: "virtual"}},
			}}
			err := (mod{}).distributed(t.Context(), env, verb, "", revision, engine, []string{"missing"}, false, fixMode{}, false, false)
			if err == nil || !strings.Contains(err.Error(), "missing") {
				t.Fatalf("distributed %s invalid selection = %v", verb, err)
			}
			if verb == "doctor" && len(h.calls) != 0 {
				t.Fatalf("doctor called the hub before resolving locally: %v", h.calls)
			}
			if verb == "up" && (len(h.calls) != 1 || h.calls[0] != "devstack.recover") {
				t.Fatalf("up calls after invalid selection = %v", h.calls)
			}
		})
	}
}

func TestDistributedPlansAnUploadedProjectBundle(t *testing.T) {
	t.Setenv("GITSI_GATEWAY_DIR", t.TempDir())
	source := filepath.Join(t.TempDir(), "devstack.yml")
	const content = `{"x-devstack":{"version":1,"project":"shop","mode":"hub","environments":{"dev":{}},"components":{"api":{"kind":"virtual"}},"selections":{"default":["api"]}}}`
	if err := os.WriteFile(source, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	manifest, err := devstack.Read(t.Context(), nil, source)
	if err != nil {
		t.Fatal(err)
	}
	store := &mailbox.Store{Root: t.TempDir()}
	h := &hubFake{ops: map[string]hubop.Handler{
		"devstack.plan": func(_ context.Context, raw json.RawMessage, _ func(hubop.Event)) (any, error) {
			var req request
			if err := json.Unmarshal(raw, &req); err != nil {
				return nil, err
			}
			if req.Project != "shop" || req.Environment != "dev" || req.Item == "" || !slices.Equal(req.Roots, []string{"api"}) {
				t.Fatalf("plan request = %+v", req)
			}
			return devstack.Plan{Project: "shop", Environment: "dev", Components: []devstack.Planned{{Name: "api", Kind: "virtual"}}}, nil
		},
	}}
	env, stdout, _ := edgeEnv(h)
	env.Quiet = true
	env.Config.Policy.Audit = false
	env.Transport = bundleTransport{hubFake: h, store: store}
	err = (mod{}).distributed(t.Context(), env, "plan", source, "", devstack.Engine{Env: "dev", Manifest: manifest}, []string{"api"}, false, fixMode{}, false, false)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(h.calls, []string{"devstack.plan"}) {
		t.Fatalf("hub calls = %v", h.calls)
	}
	if !strings.Contains(stdout.String(), "api") {
		t.Fatalf("plan output = %q", stdout.String())
	}
}

func TestDistributedUpUploadsBundleAndAppliesAResolvedVirtualSelection(t *testing.T) {
	t.Setenv("GITSI_GATEWAY_DIR", t.TempDir())
	source := filepath.Join(t.TempDir(), "devstack.yml")
	const content = `{"x-devstack":{"version":1,"project":"shop","mode":"local","environments":{"local":{}},"components":{"api":{"kind":"virtual"}},"selections":{"default":["api"]}}}`
	if err := os.WriteFile(source, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	manifest, err := devstack.Read(t.Context(), nil, source)
	if err != nil {
		t.Fatal(err)
	}
	h := &hubFake{ops: map[string]hubop.Handler{
		"devstack.recover": answer(devstack.State{Stage: "idle"}),
		"devstack.check":   answer(nil),
		"devstack.up": func(_ context.Context, raw json.RawMessage, _ func(hubop.Event)) (any, error) {
			var req request
			if err := json.Unmarshal(raw, &req); err != nil {
				return nil, err
			}
			if req.Item == "" || !slices.Equal(req.Roots, []string{"api"}) {
				t.Fatalf("up request did not include uploaded project and selection: %+v", req)
			}
			return devstack.State{Stage: "ready", Applied: &devstack.Plan{Project: "shop", Environment: "local", Requested: []string{"api"}}}, nil
		},
	}}
	env, stdout, _ := edgeEnv(h)
	env.Quiet = true
	env.Config.Policy.Audit = false
	env.Transport = bundleTransport{hubFake: h, store: &mailbox.Store{Root: t.TempDir()}}
	err = (mod{}).distributed(t.Context(), env, "up", source, "", devstack.Engine{Env: "local", Manifest: manifest}, []string{"api"}, false, fixMode{}, false, false)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(h.calls, []string{"devstack.recover", "devstack.check", "devstack.up"}) {
		t.Fatalf("up hub calls = %v", h.calls)
	}
	if !strings.Contains(stdout.String(), "Stage: ready") {
		t.Fatalf("up result = %q", stdout.String())
	}
}

func TestSendBundleReturnsMailboxStoreFailure(t *testing.T) {
	source := filepath.Join(t.TempDir(), "devstack.yml")
	const content = `{"x-devstack":{"version":1,"project":"shop","mode":"hub","environments":{"dev":{}},"components":{"api":{"kind":"virtual"}},"selections":{"default":["api"]}}}`
	if err := os.WriteFile(source, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	manifest, err := devstack.Read(t.Context(), nil, source)
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(root, []byte("occupied"), 0o600); err != nil {
		t.Fatal(err)
	}
	fake := &hubFake{}
	env, _, _ := edgeEnv(fake)
	env.Transport = bundleTransport{hubFake: fake, store: &mailbox.Store{Root: root}}
	if _, err := sendBundle(t.Context(), env, source, manifest, false); err == nil {
		t.Fatal("mailbox storage failure was ignored")
	}
}
