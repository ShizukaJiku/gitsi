package devstackcmd

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/devstack"
	"github.com/ShizukaJiku/gitsi/internal/hubop"
	"github.com/ShizukaJiku/gitsi/internal/module"
)

func TestDistributedUpHonorsHubPreflight(t *testing.T) {
	t.Setenv("GITSI_GATEWAY_DIR", t.TempDir())
	const revision = "0123456789abcdef"
	for _, tc := range []struct {
		name       string
		blocked    bool
		checkFails bool
		applyFails bool
		wantCalls  []string
	}{
		{name: "applies after check", wantCalls: []string{"devstack.recover", "devstack.doctor", "devstack.check", "devstack.up"}},
		{name: "doctor blocks", blocked: true, wantCalls: []string{"devstack.recover", "devstack.doctor"}},
		{name: "check fails", checkFails: true, wantCalls: []string{"devstack.recover", "devstack.doctor", "devstack.check"}},
		{name: "hub answers with apply failure", applyFails: true, wantCalls: []string{"devstack.recover", "devstack.doctor", "devstack.check", "devstack.up"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			engine := devstack.Engine{Env: "local", Manifest: devstack.Manifest{
				Project:      "shop",
				Environments: map[string]devstack.Environment{"local": {}},
				Components:   map[string]devstack.Component{"api": {Kind: "virtual"}},
			}}
			requestFor := func(raw json.RawMessage) request {
				t.Helper()
				var req request
				if err := json.Unmarshal(raw, &req); err != nil {
					t.Fatal(err)
				}
				if req.Project != "shop" || req.Environment != "local" || req.Revision != revision {
					t.Fatalf("invalid request %+v", req)
				}
				return req
			}
			hub := &hubFake{ops: map[string]hubop.Handler{
				"devstack.recover": answer(devstack.State{Applied: &devstack.Plan{Environment: "local", Requested: []string{"api"}}}),
				"devstack.doctor": func(_ context.Context, raw json.RawMessage, _ func(hubop.Event)) (any, error) {
					if req := requestFor(raw); !slices.Equal(req.Roots, []string{"api"}) {
						t.Fatalf("doctor did not include the existing selection: %+v", req)
					}
					var findings []devstack.Finding
					if tc.blocked {
						findings = []devstack.Finding{{Side: "hub", Level: "blocking", Message: "compose unavailable"}}
					}
					return map[string]any{"findings": findings}, nil
				},
				"devstack.check": func(_ context.Context, raw json.RawMessage, _ func(hubop.Event)) (any, error) {
					requestFor(raw)
					if tc.checkFails {
						return nil, errors.New("workspace unavailable")
					}
					return nil, nil
				},
				"devstack.up": func(_ context.Context, raw json.RawMessage, _ func(hubop.Event)) (any, error) {
					req := requestFor(raw)
					if !slices.Equal(req.Roots, []string{"api"}) || req.Item != "" || req.Proxy != "" {
						t.Fatalf("unexpected apply request %+v", req)
					}
					if tc.applyFails {
						return nil, errors.New("hub rejected apply")
					}
					return devstack.State{Stage: "ready"}, nil
				},
			}}
			env, stdout, stderr := edgeEnv(hub)
			env.Config.Policy.Audit = false
			err := (mod{}).distributed(t.Context(), env, "up", "", revision, engine, nil, false, fixMode{}, updateMode{}, false, false, false)
			switch {
			case tc.blocked:
				var exit *module.ExitError
				if !errors.As(err, &exit) || exit.Code != 1 || !strings.Contains(stderr.String(), "compose unavailable") {
					t.Fatalf("doctor returned %v, stderr %q", err, stderr)
				}
			case tc.checkFails:
				if err == nil || !strings.Contains(err.Error(), "workspace unavailable") {
					t.Fatalf("expected hub check error, got %v", err)
				}
			case tc.applyFails:
				if err == nil || !strings.Contains(err.Error(), "hub rejected apply") {
					t.Fatalf("expected answered hub apply error, got %v", err)
				}
			default:
				if err != nil || !strings.Contains(stdout.String(), "Stage: ready") {
					t.Fatalf("apply returned %v, stdout %q", err, stdout)
				}
			}
			if !slices.Equal(hub.calls, tc.wantCalls) {
				t.Fatalf("hub calls %v, want %v", hub.calls, tc.wantCalls)
			}
		})
	}
}
