package devstack

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/gateway"
)

func TestTransitionRetainsOnlyImagesDockerCanStillFind(t *testing.T) {
	item := Planned{Name: "api", Kind: "service", Compose: "sample/api"}
	for _, tc := range []struct {
		name                      string
		tagErr                    error
		wantRetained, wantFailure bool
	}{
		{name: "retained", wantRetained: true},
		{name: "pruned image", tagErr: errors.New("No such image: sha256:old")},
		{name: "daemon failed", tagErr: errors.New("daemon disconnected"), wantRetained: true, wantFailure: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := fixture(t)
			e.Work = t.TempDir()
			e.Run = func(_ context.Context, _ string, _ map[string]string, _ io.Reader, args ...string) ([]byte, error) {
				switch {
				case args[1] == "ps":
					return []byte("container1\n"), nil
				case args[1] == "inspect":
					return []byte("api fixture/api sha256:old container1\n"), nil
				case slices.Equal(args[1:3], []string{"image", "tag"}):
					if args[3] != "sha256:old" || !strings.HasPrefix(args[4], "gitsi-devstack-history:") {
						t.Fatalf("unexpected retain command %v", args)
					}
					return nil, tc.tagErr
				default:
					t.Fatalf("unexpected Docker arguments %v", args)
					return nil, nil
				}
			}
			state := State{Applied: &Plan{Project: "shop", Environment: "local", Components: []Planned{item}}, effective: "effective-old"}
			err := e.begin(t.Context(), e, &state)
			if tc.wantFailure {
				if !errors.Is(err, tc.tagErr) || !strings.Contains(err.Error(), "retain deployed image") {
					t.Fatalf("begin returned %v", err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			current, err := e.Status()
			if err != nil || current.change == nil {
				t.Fatalf("no recorded transition: %+v, %v", current, err)
			}
			image := current.change.Images[e.identity(item)]
			if image.ID != "sha256:old" || (image.Retained != "") != tc.wantRetained {
				t.Fatalf("recorded image %+v, retain expected %v", image, tc.wantRetained)
			}
		})
	}
}

func TestSelectionOwnershipRefusesUntrackedComposeContainers(t *testing.T) {
	item := Planned{Name: "api", Kind: "service", Compose: "sample/api"}
	next := Plan{Components: []Planned{item}}
	inspectError := errors.New("Docker inspect failed")
	for _, tc := range []struct {
		name       string
		stopped    []string
		inspectErr error
		want       string
	}{
		{name: "unknown container", want: "outside this devstack workspace"},
		{name: "previously stopped", stopped: []string{"container1"}},
		{name: "inspect failed", inspectErr: inspectError, want: "cannot identify running Compose images"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := fixture(t)
			e.Run = func(_ context.Context, _ string, _ map[string]string, _ io.Reader, args ...string) ([]byte, error) {
				if args[1] == "ps" {
					return []byte("container1\n"), nil
				}
				return []byte("api fixture/api sha256:old container1\n"), tc.inspectErr
			}
			prior := State{stopped: map[string][]string{e.identity(item): tc.stopped}}
			err := e.checkSelectionOwnership(t.Context(), next, e, prior)
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Fatalf("check ownership returned %v, want %q", err, tc.want)
			}
		})
	}
}

func TestRecoveryRetriesAListenerRestoreAndKeepsTheJournalUntilSuccess(t *testing.T) {
	e := fixture(t)
	e.Work = t.TempDir()
	const discarded = "effective-interrupted"
	if err := os.Mkdir(filepath.Join(e.Work, discarded), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(e.routesFile()), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(e.routesFile(), []byte("interrupted routes"), 0o600); err != nil {
		t.Fatal(err)
	}
	key := gateway.DevstackListenerName("shop", "db")
	old := &gateway.DevstackListener{Port: 9100, Revision: 1}
	next := &gateway.DevstackListener{Port: 9100, Revision: 2}
	cutover := listenerChange{
		Before: map[string]*gateway.DevstackListener{key: old},
		After:  map[string]*gateway.DevstackListener{key: next},
	}
	state := State{Stage: "cutover", change: &transition{
		Effective: discarded, Listeners: []listenerChange{cutover},
		RoutesCaptured: true, Routes: []byte("previous routes"), RouteMarker: []byte("previous marker"),
	}}
	if err := e.save(&state); err != nil {
		t.Fatal(err)
	}
	gatewayFailure := errors.New("temporarily unavailable")
	calls := 0
	e.Gateway = func(ctx context.Context, _ Engine, cmd gateway.Command) (json.RawMessage, error) {
		calls++
		if ctx.Err() != nil || cmd.Action != "restore" || cmd.Before[key] == nil || cmd.After[key] == nil ||
			*cmd.Before[key] != *next || *cmd.After[key] != *old {
			t.Fatalf("unexpected recovery call %+v, context %v", cmd, ctx.Err())
		}
		if calls == 1 {
			return nil, gatewayFailure
		}
		return nil, nil
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := e.Recover(ctx); !errors.Is(err, gatewayFailure) {
		t.Fatalf("first recovery returned %v", err)
	}
	current, err := e.Status()
	if err != nil || !current.InProgress || !strings.Contains(current.Restoration, gatewayFailure.Error()) ||
		current.Failure != "interrupted during cutover" {
		t.Fatalf("failed recovery left state %+v, error %v", current, err)
	}
	if _, err := os.Stat(filepath.Join(e.Work, discarded)); err != nil {
		t.Fatalf("failed recovery removed the pending snapshot: %v", err)
	}
	if err := e.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	current, err = e.Status()
	if err != nil || current.InProgress || current.Restoration != "restored" || calls != 2 {
		t.Fatalf("retry left state %+v, calls %d, error %v", current, calls, err)
	}
	for path, want := range map[string]string{e.routesFile(): "previous routes", e.routesMarker(): "previous marker"} {
		if data, err := os.ReadFile(path); err != nil || string(data) != want {
			t.Errorf("restored %s = %q, error %v", path, data, err)
		}
	}
	if _, err := os.Stat(filepath.Join(e.Work, discarded)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("recovery left the pending snapshot: %v", err)
	}
}

func TestForPlanUpdatesEnvironmentAndLoadsAlternateHubSource(t *testing.T) {
	e := Engine{Env: "local", Source: "original", Manifest: Manifest{Mode: "hub"}, Run: Exec}
	unchanged, err := e.forPlan(context.Background(), nil, "alternate")
	if err != nil || unchanged.Source != "original" || unchanged.Env != "local" {
		t.Fatalf("nil plan changed engine: %+v, %v", unchanged, err)
	}
	p := &Plan{Environment: "dev"}
	local, err := e.forPlan(context.Background(), p, "original")
	if err != nil || local.Env != "dev" || local.Source != "original" {
		t.Fatalf("same-source plan = %+v, %v", local, err)
	}
	alternate := t.TempDir()
	want := Manifest{Version: 1, Project: "shop", Mode: "hub", Compose: map[string]Group{"app": {Files: []string{"compose.yml"}}},
		Components: map[string]Component{"api": {Group: "app", Service: "api"}}, Environments: map[string]Environment{"dev": {}}}
	raw, err := json.Marshal(map[string]Manifest{"x-devstack": want})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(alternate, "devstack.yml"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	loaded, err := e.forPlan(context.Background(), p, alternate)
	if err != nil || loaded.Source != alternate || loaded.Env != "dev" || loaded.Manifest.Project != "shop" {
		t.Fatalf("alternate hub source = %+v, %v", loaded, err)
	}
	if _, err := e.forPlan(context.Background(), p, filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Fatal("missing alternate manifest accepted")
	}
}
