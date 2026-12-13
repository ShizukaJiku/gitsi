package devstack

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"slices"
)

func TestConnectRoutesHandlesOptionalAndPrivateNetworkPaths(t *testing.T) {
	remotePlan := Plan{Components: []Planned{{Name: "db", Kind: "remote"}}}
	if err := (Engine{}).connectRoutes(t.Context(), remotePlan); err != nil {
		t.Fatalf("routing without a gateway config: %v", err)
	}
	e := Engine{Manifest: Manifest{Routing: &Routing{Proxy: "gateway"}}}
	if err := e.connectRoutes(t.Context(), Plan{}); err != nil {
		t.Fatalf("route config without remotes: %v", err)
	}

	e.Manifest.Routing.Connect = &Step{Command: []string{"connect-private"}}
	e.Run = func(_ context.Context, _ string, _ map[string]string, _ io.Reader, args ...string) ([]byte, error) {
		if !slices.Equal(args, []string{"connect-private"}) {
			t.Fatalf("connect step args = %v", args)
		}
		return nil, nil
	}
	if err := e.connectRoutes(t.Context(), remotePlan); err != nil {
		t.Fatalf("project connect step: %v", err)
	}
	e.Run = func(context.Context, string, map[string]string, io.Reader, ...string) ([]byte, error) {
		return nil, errors.New("private network unavailable")
	}
	if err := e.connectRoutes(t.Context(), remotePlan); err == nil || !strings.Contains(err.Error(), "gateway: connect private gateway network: private network unavailable") {
		t.Fatalf("failed project connect step = %v", err)
	}

	e.Manifest.Routing.Connect = nil
	e.Manifest.Routing.ConnectNetwork = "private-net"
	e.Manifest.Components = map[string]Component{"gateway": {Group: "app", Service: "gateway"}}
	for _, tc := range []struct {
		name      string
		networks  string
		failAt    string
		wantError string
		wantAdd   bool
	}{
		{name: "already attached", networks: `{"private-net":{}}`},
		{name: "attach succeeds", networks: `{}`, wantAdd: true},
		{name: "cannot find proxy", failAt: "ps", wantError: "cannot locate the running Compose proxy"},
		{name: "cannot inspect proxy", failAt: "inspect", wantError: "cannot inspect the Compose proxy networks"},
		{name: "network connect fails", networks: `{}`, failAt: "network connect", wantAdd: true, wantError: "synthetic attach failure"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			added := false
			e.Run = func(_ context.Context, _ string, _ map[string]string, _ io.Reader, args ...string) ([]byte, error) {
				if slices.Contains(args, tc.failAt) && tc.failAt != "network connect" {
					return nil, errors.New("synthetic inspect failure")
				}
				switch {
				case slices.Contains(args, "ps"):
					return []byte("gateway-container\n"), nil
				case slices.Contains(args, "inspect"):
					return []byte(tc.networks), nil
				case slices.Contains(args, "connect"):
					added = true
					if tc.failAt == "network connect" {
						return nil, errors.New("synthetic attach failure")
					}
					return nil, nil
				default:
					t.Fatalf("unexpected docker args: %v", args)
					return nil, nil
				}
			}
			err := e.connectRoutes(t.Context(), remotePlan)
			if tc.wantError == "" && err != nil || tc.wantError != "" && (err == nil || !strings.Contains(err.Error(), tc.wantError)) {
				t.Fatalf("connectRoutes error = %v, want %q", err, tc.wantError)
			}
			if added != tc.wantAdd {
				t.Fatalf("network connect called=%v, want %v", added, tc.wantAdd)
			}
		})
	}
}
