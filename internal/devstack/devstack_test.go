package devstack

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const fixtureModel = `{"services":{"api":{"image":"fixture/api","depends_on":{"db":{"condition":"service_healthy"}}},"db":{"image":"fixture/db"},"unrelated":{"image":"fixture/no"},"worker":{"image":"fixture/worker"}}}`

func fixture(t *testing.T) Engine {
	t.Helper()
	dir := t.TempDir()
	return Engine{
		Source: dir, Work: filepath.Join(dir, "work"), Env: "local",
		Manifest: Manifest{
			Version: 1, Project: "example", Mode: "local",
			Compose:      map[string]Group{"sample": {Files: []string{"compose.yaml"}}},
			Environments: map[string]Environment{"local": {}, "dev": {}},
			Components: map[string]Component{
				"db":        {Group: "sample", Service: "db", Kind: "infra"},
				"api":       {Group: "sample", Service: "api", Uses: []string{"unrelated"}},
				"worker":    {Group: "sample", Service: "worker", Requires: []string{"db"}},
				"unrelated": {Group: "sample", Service: "unrelated"},
			},
		},
		Run: func(_ context.Context, _ string, _ map[string]string, _ io.Reader, args ...string) ([]byte, error) {
			if slices.Contains(args, "--format") && slices.Contains(args, "config") {
				return []byte(fixtureModel), nil
			}
			return nil, nil
		},
	}
}

func TestSelectionUsesComposeAndSkipsUses(t *testing.T) {
	e := fixture(t)
	p, err := e.Resolve(t.Context(), []string{"api"})
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Components) != 2 || p.Components[0].Name != "db" || p.Components[1].Name != "api" ||
		!slices.Contains(p.Components[0].Reasons, "required by api (Compose)") {
		t.Fatalf("unexpected plan: %#v", p.Components)
	}
	info, err := e.Inspect(t.Context(), "db")
	if err != nil || !slices.Equal(info.RequiredBy, []string{"api", "worker"}) {
		t.Fatalf("inspect = %#v, %v", info, err)
	}
	e.Manifest.Conflicts = [][]string{{"api", "worker"}}
	if _, err := e.Resolve(t.Context(), []string{"api", "worker"}); err == nil || !strings.Contains(err.Error(), "incompatible") {
		t.Fatalf("expected incompatible selection, got %v", err)
	}
}

func TestPreviewReportsMissingBuildToolForSelection(t *testing.T) {
	const tool = "gitsi-test-unavailable-build-tool"
	e := fixture(t)
	api := e.Manifest.Components["api"]
	api.Build = &Build{Command: []string{tool}, Tools: []string{tool}}
	e.Manifest.Components["api"] = api

	p, err := e.Preview(t.Context(), []string{"api"}, State{})
	if err != nil || len(p.Errors) != 1 || !strings.Contains(p.Errors[0], "api: "+tool+" was not found") {
		t.Fatalf("plan errors = %v, preview error = %v", p.Errors, err)
	}
	p, err = e.Preview(t.Context(), []string{"worker"}, State{})
	if err != nil || len(p.Errors) != 0 {
		t.Fatalf("unrelated plan errors = %v, preview error = %v", p.Errors, err)
	}
}

func TestRemoteDependencyDoesNotFollowLocalGraph(t *testing.T) {
	e := fixture(t)
	e.Env = "dev"
	e.Manifest.Components["backend"] = Component{Kind: "virtual", Requires: []string{"worker"}}
	worker := e.Manifest.Components["worker"]
	worker.Requires = []string{"backend"}
	e.Manifest.Components["worker"] = worker
	e.Manifest.Environments["dev"] = Environment{Targets: map[string]Target{"backend": {AddressVar: "DEV_BACKEND", Port: 9191, Protocol: "TCP"}}}
	p, err := e.Resolve(t.Context(), []string{"worker"})
	if err != nil || len(p.Components) != 2 || p.Components[0].Kind != "remote" {
		t.Fatalf("remote selection: %#v, %v", p, err)
	}
	if err := e.ValidateTargets(p); err == nil || !strings.Contains(err.Error(), "DEV_BACKEND") {
		t.Fatal(err)
	}
	t.Setenv("DEV_BACKEND", "127.0.0.1:9192")
	if err := e.ValidateTargets(p); err != nil {
		t.Fatal(err)
	}
	e.Env = "local"
	if _, err := e.Resolve(t.Context(), []string{"worker"}); err == nil || !strings.Contains(err.Error(), "worker -> backend -> worker") {
		t.Fatalf("expected a local startup cycle, got %v", err)
	}
}

func TestApplyFailureAndStopPreserveOtherRoots(t *testing.T) {
	e := fixture(t)
	api := e.Manifest.Components["api"]
	api.Required = []string{"DATABASE_TOKEN"}
	e.Manifest.Components["api"] = api
	var started, stopped []string
	run := e.Run
	fail := false
	value := ""
	e.Run = func(ctx context.Context, dir string, env map[string]string, in io.Reader, args ...string) ([]byte, error) {
		switch {
		case slices.Contains(args, "--environment"):
			return []byte("DATABASE_TOKEN=" + value + "\n"), nil
		case slices.Contains(args, "--wait"):
			started = append(started, args[len(args)-1])
			if fail {
				return nil, errors.New("synthetic health failure")
			}
		case slices.Contains(args, "stop"):
			stopped = append(stopped, args[len(args)-1])
		}
		return run(ctx, dir, env, in, args...)
	}
	if _, err := e.Apply(t.Context(), []string{"api"}, false); err == nil || !strings.Contains(err.Error(), "DATABASE_TOKEN") || len(started) != 0 {
		t.Fatalf("incomplete values should block before start: %v, %v", err, started)
	}
	value = "fixture-secret"
	fail = true
	if _, err := e.Apply(t.Context(), []string{"api"}, false); err == nil {
		t.Fatal("expected health failure")
	}
	state, err := e.Status()
	if err != nil || state.Applied != nil || state.Pending == nil || state.Stage != "infrastructure and jobs" {
		t.Fatalf("unexpected failure state: %#v, %v", state, err)
	}
	if state.Restoration != "restored" || state.Component != "db" || !slices.Equal(stopped, []string{"db"}) {
		t.Fatalf("infrastructure recovery: %#v, stopped=%v", state, stopped)
	}
	fail = false
	stopped = nil
	if _, err := e.Apply(t.Context(), []string{"api", "worker"}, false); err != nil {
		t.Fatal(err)
	}
	state, err = e.Stop(t.Context(), []string{"api"})
	if err != nil || !slices.Equal(stopped, []string{"api"}) || !slices.Equal(state.Applied.Requested, []string{"worker"}) {
		t.Fatalf("stopped=%v state=%#v err=%v", stopped, state, err)
	}
	b, err := json.Marshal(state)
	if err != nil || bytes.Contains(b, []byte("fixture-secret")) {
		t.Fatalf("state leaked private configuration: %v", err)
	}
	// What a selected service needs stops only with Force, and then stays off until an up names it.
	runs := func(s State) (names []string) {
		for _, c := range s.Applied.Components {
			names = append(names, c.Name)
		}
		slices.Sort(names)
		return names
	}
	stopped = nil
	if state, err = e.Stop(t.Context(), []string{"db"}); err != nil || len(stopped) != 0 || !slices.Equal(runs(state), []string{"db", "worker"}) {
		t.Fatalf("without force: stopped=%v runs=%v err=%v", stopped, runs(state), err)
	}
	e.Force = true
	if state, err = e.Stop(t.Context(), []string{"db"}); err != nil || !slices.Equal(stopped, []string{"db"}) || !slices.Equal(runs(state), []string{"worker"}) {
		t.Fatalf("with force: stopped=%v runs=%v err=%v", stopped, runs(state), err)
	}
	e.Force = false
	if state, err = e.Apply(t.Context(), []string{"worker"}, false); err != nil || !slices.Equal(runs(state), []string{"worker"}) || !slices.Equal(state.Off, []string{"api", "db"}) {
		t.Fatalf("up must leave it off: runs=%v off=%v err=%v", runs(state), state.Off, err)
	}
	if state, err = e.Apply(t.Context(), []string{"db"}, false); err != nil || !slices.Equal(runs(state), []string{"db", "worker"}) || !slices.Equal(state.Off, []string{"api"}) || len(state.Without) != 0 {
		t.Fatalf("up naming it: runs=%v off=%v err=%v", runs(state), state.Off, err)
	}
}

func TestInvalidReloadRestoresRoutes(t *testing.T) {
	e := fixture(t)
	e.Env = "dev"
	e.Manifest.Routing = &Routing{Proxy: "db", Address: "private-gateway", Routes: map[string]Route{"db": {Listen: 18080, Local: "db:5432"}}}
	e.Manifest.Environments["dev"] = Environment{Targets: map[string]Target{"db": {Port: 19121}}}
	if err := e.initRoutes(); err != nil {
		t.Fatal(err)
	}
	old, err := os.ReadFile(e.routesFile())
	if err != nil {
		t.Fatal(err)
	}
	var reloaded int
	e.Run = func(_ context.Context, _ string, _ map[string]string, _ io.Reader, args ...string) ([]byte, error) {
		if slices.Contains(args, "reload") {
			reloaded++
			if reloaded == 1 {
				return nil, errors.New("reload failed")
			}
		}
		return nil, nil
	}
	p := Plan{Components: []Planned{{Name: "db", Kind: "infra", Compose: "sample/db"}, {Name: "db", Kind: "remote"}}}
	s := State{Applied: &p, Pending: &p, Source: e.Source, PendingSource: e.Source, Builds: map[string]string{}, Jobs: map[string]string{}}
	if err := e.begin(t.Context(), e, &s); err != nil {
		t.Fatal(err)
	}
	err = e.switchRoutes(t.Context(), p, &s, "")
	if err == nil {
		t.Fatal("expected reload failure")
	}
	if err := e.recover(t.Context(), &s); err != nil || reloaded != 2 {
		t.Fatalf("reload: %v, attempts %d", err, reloaded)
	}
	if got, err := os.ReadFile(e.routesFile()); err != nil || !bytes.Equal(old, got) {
		t.Fatalf("original routes not restored: %s, %v", got, err)
	}
}

func TestMissingBranchNamesRepository(t *testing.T) {
	e := fixture(t)
	e.Manifest.Repositories = map[string]Repository{"backend": {Origin: "https://example.invalid/backend", Branch: "development"}}
	for failure, want := range map[string]string{
		"git.exe: command failed (exit status 2)":                                  "backend: https://example.invalid/backend has no branch development",
		"git.exe: command failed (exit status 128): Host key verification failed.": "backend: could not read branch development from https://example.invalid/backend: git.exe: command failed (exit status 128): Host key verification failed.",
	} {
		e.Run = func(context.Context, string, map[string]string, io.Reader, ...string) ([]byte, error) {
			return nil, errors.New(failure)
		}
		p := Plan{Revisions: map[string]string{"backend": ""}}
		if err := e.ResolveVersions(t.Context(), &p); err == nil || err.Error() != want {
			t.Errorf("got %v, want %s", err, want)
		}
	}
}

func TestStopResumesInterruptedRecovery(t *testing.T) {
	e := fixture(t)
	s, err := e.Apply(t.Context(), []string{"api"}, false)
	if err != nil {
		t.Fatal(err)
	}
	next := e
	next.Env = "dev"
	pending, err := next.Resolve(t.Context(), []string{"api", "worker"})
	if err != nil {
		t.Fatal(err)
	}
	s.Pending, s.PendingSource, s.Stage, s.Component = &pending, next.Source, "services", "api"
	if err := next.begin(t.Context(), e, &s); err != nil {
		t.Fatal(err)
	}
	for _, item := range pending.Components {
		if err := next.touch(&s, item); err != nil {
			t.Fatal(err)
		}
	}
	run := e.Run
	fail := true
	var operations []string
	e.Run = func(ctx context.Context, dir string, env map[string]string, stdin io.Reader, args ...string) ([]byte, error) {
		name := args[len(args)-1]
		switch {
		case slices.Contains(args, "up") && name == "api":
			operations = append(operations, "restore "+name)
			if fail {
				return nil, errors.New("Docker unavailable during recovery")
			}
		case slices.Contains(args, "stop") && name == "api":
			operations = append(operations, "stop "+name)
		}
		return run(ctx, dir, env, stdin, args...)
	}
	s, err = e.Stop(t.Context(), nil)
	if err == nil || !s.InProgress || s.Stage != "services" || s.Component != "api" ||
		!strings.HasPrefix(s.Restoration, "failed:") || !slices.Equal(operations, []string{"restore api"}) {
		t.Fatalf("stop advanced before recovery: %#v, %v, %v", s, operations, err)
	}
	fail = false
	s, err = e.Stop(t.Context(), nil)
	if err != nil || s.Applied != nil || s.InProgress || !slices.Equal(operations, []string{"restore api", "restore api", "stop api"}) {
		t.Fatalf("stop did not finish recovery: %#v, %v, %v", s, operations, err)
	}
}

func TestBundleExcludesPrivateValuesAndStaysReproducible(t *testing.T) {
	e := fixture(t)
	write := func(name string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(e.Source, name), []byte(name), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("devstack.yml")
	write("compose.yaml")
	write("private.json")
	e.Manifest.Environments["local"] = Environment{Private: "private.json"}
	filename := filepath.Join(e.Source, "devstack.yml")
	var first, second bytes.Buffer
	if err := Bundle(filename, e.Manifest, &first); err != nil {
		t.Fatal(err)
	}
	if err := Bundle(filename, e.Manifest, &second); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(first.Bytes(), second.Bytes()) {
		t.Fatal("unchanged inputs produced different bundles")
	}
	e.Manifest.Files = []string{"private.json"}
	if err := Bundle(filename, e.Manifest, io.Discard); err == nil || !strings.Contains(err.Error(), "private values file") {
		t.Fatalf("private values should be blocked: %v", err)
	}
}

func TestParseValuesInputReadsJSONAndDotEnv(t *testing.T) {
	got, err := ParseValuesInput(append([]byte{0xef, 0xbb, 0xbf}, "# comment\nexport A=1\nB = two words \nC=\"quoted # not a comment\"\nD='single'\n\nKEY=\"-----BEGIN\\nabc\\n-----END\"\nML=\"line1\nline2\"\n"...))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"A": "1", "B": "two words", "C": "quoted # not a comment", "D": "single", "KEY": "-----BEGIN\nabc\n-----END", "ML": "line1\nline2"}
	if len(got) != len(want) {
		t.Fatalf("got %v", got)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %q, want %q", k, got[k], v)
		}
	}
	if j, err := ParseValuesInput([]byte(` {"X":"y"}`)); err != nil || j["X"] != "y" {
		t.Fatalf("json = %v, %v", j, err)
	}
	for _, bad := range []string{"no equals", "A=\"never closes", "COMPOSE_X=1", "1BAD=2"} {
		if _, err := ParseValuesInput([]byte(bad)); err == nil {
			t.Errorf("%q must be refused", bad)
		}
	}
}
func TestTargetProtocolIsDerivedWhenOmitted(t *testing.T) {
	m := Manifest{Environments: map[string]Environment{"dev": {Targets: map[string]Target{
		"a": {}, "b": {Check: &TargetCheck{Kind: "postgres"}}, "c": {Protocol: "custom"}}}}}
	m.defaultProtocols()
	got := m.Environments["dev"].Targets
	if got["a"].Protocol != "TCP" || got["b"].Protocol != "POSTGRES" || got["c"].Protocol != "custom" {
		t.Fatalf("protocols = %q %q %q", got["a"].Protocol, got["b"].Protocol, got["c"].Protocol)
	}
}
