package devstackcmd

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/devstack"
	"github.com/ShizukaJiku/gitsi/internal/hubop"
	"github.com/ShizukaJiku/gitsi/internal/module"
)

func TestHubRoutesWithoutAppliedSourceExplainsHowToStart(t *testing.T) {
	root := t.TempDir()
	t.Setenv("GITSI_DEVSTACK_HOME", root)
	t.Setenv("DOCKER_CONFIG", t.TempDir())
	if err := os.MkdirAll(filepath.Join(root, "shop"), 0o700); err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.Role = config.RoleHub
	env := &module.Env{Config: cfg}
	raw, err := json.Marshal(request{Project: "shop", Environment: "dev"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = hubRun(t.Context(), env, "routes", raw, func(hubop.Event) {})
	if err == nil || !strings.Contains(err.Error(), "nothing is applied for this project: run devstack up first") {
		t.Fatalf("routes without an applied source returned %v", err)
	}
}

func TestHubStopAndRecoverWithoutAppliedSourceAreNoOps(t *testing.T) {
	root := t.TempDir()
	t.Setenv("GITSI_DEVSTACK_HOME", root)
	t.Setenv("DOCKER_CONFIG", t.TempDir())
	if err := os.MkdirAll(filepath.Join(root, "shop"), 0o700); err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.Role = config.RoleHub
	env := &module.Env{Config: cfg}
	raw, err := json.Marshal(request{Project: "shop", Environment: "dev"})
	if err != nil {
		t.Fatal(err)
	}
	for _, verb := range []string{"stop", "recover"} {
		t.Run(verb, func(t *testing.T) {
			got, err := hubRun(t.Context(), env, verb, raw, func(hubop.Event) {})
			if err != nil {
				t.Fatal(err)
			}
			state, ok := got.(devstack.State)
			if !ok || state.Applied != nil || state.Stage != "" {
				t.Fatalf("%s without an applied source returned %#v", verb, got)
			}
		})
	}
}

func TestDevelopOpReportsAllMatchingAppliedServices(t *testing.T) {
	root := t.TempDir()
	t.Setenv("GITSI_DEVSTACK_HOME", root)
	for project, service := range map[string]string{"billing": "worker", "shop": "api"} {
		work := filepath.Join(root, project)
		if err := os.MkdirAll(work, 0o700); err != nil {
			t.Fatal(err)
		}
		state := devstack.State{Applied: &devstack.Plan{
			Environment: "dev",
			Components:  []devstack.Planned{{Name: service, Kind: "service", Repo: "orders"}},
		}}
		raw, err := json.Marshal(state)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(work, "state.json"), raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	args := debugArgs{Repos: []string{"orders"}, Edge: "dev@laptop", Base: strings.Repeat("a", 40)}
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.Role = config.RoleHub
	reply, err := developOp(t.Context(), &module.Env{Config: cfg}, raw, func(hubop.Event) {})
	if err != nil {
		t.Fatal(err)
	}
	got, ok := reply.(debugResult)
	if !ok {
		t.Fatalf("develop response has type %T, want debugResult", reply)
	}
	want := []debugCandidate{{Project: "billing", Service: "worker", Environment: "dev"}, {Project: "shop", Service: "api", Environment: "dev"}}
	if !reflect.DeepEqual(got.Candidates, want) {
		t.Fatalf("candidates = %#v, want %#v", got.Candidates, want)
	}
}

func TestImportConfigRejectsEmptyAndOversizedInputBeforeWriting(t *testing.T) {
	for _, tc := range []struct {
		name  string
		input string
		want  string
	}{
		{name: "empty object", input: `{}`, want: "provide a JSON object of private values"},
		{name: "over one MiB", input: strings.Repeat("x", (1<<20)+1), want: "exceeds 1 MiB"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			work := t.TempDir()
			engine := devstack.Engine{Work: work, Env: "dev", Manifest: devstack.Manifest{Project: "shop"}}
			env := &module.Env{Stdin: strings.NewReader(tc.input)}
			err := importConfig(t.Context(), env, engine, false, "", "")
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("import returned %v, want error containing %q", err, tc.want)
			}
			if _, statErr := os.Stat(filepath.Join(work, "values.json")); !os.IsNotExist(statErr) {
				t.Fatalf("rejected import wrote private values: %v", statErr)
			}
		})
	}
}

func TestBooleanToConfigArgumentCount(t *testing.T) {
	if btoi(true) != 1 || btoi(false) != 0 {
		t.Fatal("boolean argument count conversion is incorrect")
	}
}

func TestDistributedDoctorChecksAnUnregisteredManifestLocally(t *testing.T) {
	hub := &hubFake{}
	env, stdout, _ := edgeEnv(hub)
	env.Quiet = true
	engine := devstack.Engine{Env: "local", Manifest: devstack.Manifest{
		Project:      "shop",
		Environments: map[string]devstack.Environment{"local": {}},
		Components:   map[string]devstack.Component{"api": {Kind: "virtual"}},
	}}
	if err := (mod{}).distributed(t.Context(), env, "doctor", "", "", engine, nil, false, fixMode{}, updateMode{}, false, false, false); err != nil {
		t.Fatal(err)
	}
	if len(hub.calls) != 0 {
		t.Fatalf("a manifest-only doctor unexpectedly called the hub: %v", hub.calls)
	}
	if !strings.Contains(stdout.String(), "The hub was NOT checked") {
		t.Fatalf("doctor omitted its manifest-only scope note: %q", stdout.String())
	}
}
