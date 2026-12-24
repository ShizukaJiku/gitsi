package devstack_test

import (
	"context"
	"errors"
	"io"
	"maps"
	"reflect"
	"slices"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/devstack"
)

func TestHubPreflightContract(t *testing.T) {
	for _, token := range []string{"", "configured"} {
		name := "missing private value"
		if token != "" {
			name = "valid configuration"
		}
		t.Run(name, func(t *testing.T) {
			e := devstack.Engine{Work: t.TempDir(), Source: t.TempDir(), Env: "dev",
				Manifest: devstack.Manifest{
					Project: "shop",
					Compose: map[string]devstack.Group{"app": {Files: []string{"compose.yml"}}},
					Components: map[string]devstack.Component{"api": {
						Group: "app", Service: "api", Required: []string{"TOKEN"},
					}},
					Environments: map[string]devstack.Environment{"dev": {
						Variables: map[string]string{"TOKEN": token},
					}},
				},
			}
			e.Run = func(_ context.Context, _ string, env map[string]string, _ io.Reader, args ...string) ([]byte, error) {
				switch {
				case slices.Contains(args, "version"), slices.Contains(args, "ps"):
					return nil, nil
				case slices.Contains(args, "config"):
					return []byte(`{"services":{"api":{"image":"fixture/api","environment":{"TOKEN":"` + env["TOKEN"] + `"}}}}`), nil
				default:
					t.Fatalf("preflight attempted an unexpected action %v", args)
					return nil, nil
				}
			}
			roots := []string{"api"}
			findings := e.DiagnoseHub(t.Context(), roots)
			err := e.Check(t.Context(), roots)
			if token == "" {
				var key *devstack.KeyError
				if !errors.As(err, &key) || key.Key != "TOKEN" {
					t.Fatalf("expected missing TOKEN, got %v", err)
				}
				if len(findings) != 1 || findings[0].Key != "TOKEN" || findings[0].Subject != "api" || !devstack.Blocks(findings) {
					t.Fatalf("expected actionable blocking finding, got %+v", findings)
				}
			} else if err != nil || devstack.Blocks(findings) {
				t.Fatalf("valid configuration blocked: %v, %+v", err, findings)
			}
			state, err := e.Status()
			if err != nil || state.Applied != nil {
				t.Fatalf("preflight must leave the project unapplied: %v", err)
			}
		})
	}
}

func TestSetupContract(t *testing.T) {
	failure := errors.New("setup failed")
	for _, tc := range []struct {
		name                 string
		check, command, want error
		ready                bool
	}{
		{name: "existing resource skips setup", ready: true},
		{name: "missing resource is provisioned", check: errors.New("resource missing"), ready: true},
		{name: "failed setup is reported", check: errors.New("resource missing"), command: failure, want: failure},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ready := tc.check == nil
			observed := false
			e := devstack.Engine{Env: "dev", Work: t.TempDir(), Source: t.TempDir(), Manifest: devstack.Manifest{
				Environments: map[string]devstack.Environment{"dev": {Variables: map[string]string{"REGION": "west"}}},
			}}
			e.Run = func(_ context.Context, dir string, env map[string]string, _ io.Reader, args ...string) ([]byte, error) {
				observed = true
				if dir != e.Source || env["REGION"] != "west" || env["GITSI_DEVSTACK_ENV"] != "dev" {
					t.Error("setup ran outside the selected project's environment")
				}
				switch args[0] {
				case "resource-ready":
					return nil, tc.check
				case "create-resource":
					if ready {
						t.Error("setup attempted to recreate an existing resource")
					}
					ready = tc.command == nil
					return nil, tc.command
				default:
					t.Fatalf("unexpected setup action %v", args)
					return nil, nil
				}
			}
			err := e.RunSetup(t.Context(), devstack.Step{Check: []string{"resource-ready"}, Command: []string{"create-resource"}})
			if !errors.Is(err, tc.want) || ready != tc.ready || !observed {
				t.Fatalf("ready=%v, checked=%v, error=%v", ready, observed, err)
			}
		})
	}
}

func TestEdgeDiagnosticsContract(t *testing.T) {
	e := devstack.Engine{Env: "dev", Manifest: devstack.Manifest{
		Environments: map[string]devstack.Environment{"dev": {Targets: map[string]devstack.Target{
			"mail":    {AddressVar: "MAIL_ADDRESS"},
			"db":      {AddressVar: "DB_ADDRESS"},
			"healthy": {AddressVar: "HEALTHY_ADDRESS"},
		}}},
	}, EdgeValues: map[string]string{"DB_ADDRESS": "invalid", "HEALTHY_ADDRESS": "service.example.test:443"}}
	plan := devstack.Plan{Components: []devstack.Planned{
		{Name: "mail", Kind: "remote"}, {Name: "db", Kind: "remote"}, {Name: "healthy", Kind: "remote"}, {Name: "local", Kind: "service"},
	}}
	got := map[string]string{}
	findings, _ := e.DiagnoseEdge(t.Context(), plan, false)
	for _, finding := range findings {
		if finding.Level != "blocking" || finding.Side != "edge" {
			t.Fatalf("unexpected finding %+v", finding)
		}
		if _, exists := got[finding.Subject]; exists {
			t.Fatalf("duplicate finding for %s", finding.Subject)
		}
		got[finding.Subject] = finding.Key
	}
	if !maps.Equal(got, map[string]string{"mail": "MAIL_ADDRESS", "db": "DB_ADDRESS"}) {
		t.Fatalf("unexpected diagnostic keys %v", got)
	}
}

func TestInStackDestinationsContract(t *testing.T) {
	e := devstack.Engine{Manifest: devstack.Manifest{Components: map[string]devstack.Component{
		"orders":   {Kind: "virtual", ServedBy: "api"},
		"billing":  {Kind: "virtual", ServedBy: "worker"},
		"external": {Kind: "virtual"},
	}}}
	p := devstack.Plan{Components: []devstack.Planned{
		{Name: "orders", Kind: "virtual"}, {Name: "billing", Kind: "virtual"}, {Name: "external", Kind: "remote"}, {Name: "api", Kind: "service", Compose: "app"},
	}}
	want := map[string]devstack.DestinationRow{
		"orders":  {Destination: "orders", ServedBy: "api", Selected: true},
		"billing": {Destination: "billing", ServedBy: "worker"},
	}
	rows := e.InStackDestinations(p)
	got := map[string]devstack.DestinationRow{}
	for _, row := range rows {
		got[row.Destination] = row
	}
	if len(rows) != len(want) || !reflect.DeepEqual(got, want) {
		t.Fatalf("unexpected destination status %+v", rows)
	}
}
