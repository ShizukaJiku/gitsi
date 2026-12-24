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

func TestUnhealthyInfrastructureIsCreatedAgain(t *testing.T) {
	for health, recreated := range map[string]bool{"unhealthy": true, "starting": false, "healthy": false} {
		e := fixture(t)
		effective := saveModel(t, e, "effective-a", fixtureModel)
		var ups []string
		e.Run = func(_ context.Context, _ string, _ map[string]string, _ io.Reader, args ...string) ([]byte, error) {
			if slices.Contains(args, "ps") {
				return []byte(`{"Service":"api","State":"running","Health":"` + health + `"}`), nil
			}
			ups = append(ups, strings.Join(args, " "))
			return nil, nil
		}
		// preserve is how a changed one is first waited for: as it is, it would never be ready
		if err := e.start(t.Context(), Planned{Name: "api", Kind: "infrastructure", Compose: "sample"}, &State{}, true, effective); err != nil {
			t.Fatal(err)
		}
		all := strings.Join(ups, "\n")
		if strings.Contains(all, "--force-recreate") != recreated || strings.Contains(all, "--no-recreate") == recreated {
			t.Errorf("%s: %s", health, all)
		}
	}
}

func TestRestoreGoesOnWithoutAnImageThatWasDeleted(t *testing.T) {
	e := fixture(t)
	effective := saveModel(t, e, "effective-a", fixtureModel)
	image := runningImage{ID: "sha256:gone", Reference: "fixture/api"}
	for _, exists := range []bool{false, true} {
		e.Run = func(_ context.Context, _ string, _ map[string]string, _ io.Reader, args ...string) ([]byte, error) {
			if slices.Contains(args, "tag") && exists {
				return nil, errors.New("docker does not answer")
			}
			if slices.Contains(args, "tag") {
				return nil, errors.New("Error response from daemon: No such image: " + image.ID)
			}
			return nil, nil
		}
		if err := e.restoreService(t.Context(), Planned{Name: "api", Compose: "sample"}, effective, image); (err != nil) != exists {
			t.Errorf("image there %v: %v", exists, err)
		}
	}
}

func TestAStackStopsWithoutItsGateway(t *testing.T) {
	plan := &Plan{Project: "shop", Components: []Planned{{Name: "db", Kind: "remote", Port: 9100, Network: "loopback"}}}
	e := Engine{Manifest: Manifest{Routing: &Routing{Gateway: "gw"}}}
	running := ""
	e.Run = func(context.Context, string, map[string]string, io.Reader, ...string) ([]byte, error) {
		return []byte(running), nil
	}
	e.Gateway = func(context.Context, Engine, gateway.Command) (json.RawMessage, error) {
		return nil, errors.New("no answer")
	}
	if changes, err := e.prepareListeners(t.Context(), e, plan, nil, true); err != nil || len(changes) != 0 {
		t.Error(changes, err)
	}
	if _, err := e.prepareListeners(t.Context(), e, plan, plan, false); err == nil {
		t.Error("an up went on without the gateway")
	}
	running = "gw\n"
	if _, err := e.prepareListeners(t.Context(), e, plan, nil, true); err == nil {
		t.Error("a gateway that runs and does not answer is a failure")
	}
}

func TestQuotedValuesMayHaveAComment(t *testing.T) {
	got, err := ParseValuesInput([]byte("USER=\"app\" # read only\nPASSWORD=\"a # b\"\nOTHER='x' # y\nLONG=\"one\ntwo\"\n"))
	if err != nil || got["USER"] != "app" || got["PASSWORD"] != "a # b" || got["OTHER"] != "x" || got["LONG"] != "one\ntwo" {
		t.Fatal(got, err)
	}
}

func TestMovedFilesOfTwoEnvironmentsDoNotMix(t *testing.T) {
	dir := t.TempDir()
	m := &Movable{Files: map[string]string{}, Values: map[string][]byte{}}
	places := map[string]string{}
	for _, env := range []string{"dev", "uat"} {
		ca := filepath.Join(dir, env, "ca.pem")
		if err := os.MkdirAll(filepath.Dir(ca), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(ca, []byte(env), 0o600); err != nil {
			t.Fatal(err)
		}
		raw, _ := json.Marshal(map[string]string{"TLS_CERT": ca})
		if err := os.WriteFile(filepath.Join(dir, env+".json"), raw, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := m.addValues(dir, "/hub", env+".json", places); err != nil {
			t.Fatal(err)
		}
	}
	if len(places) != 2 || m.Files["folders/TLS_CERT/ca.pem"] == "" || m.Files["folders/TLS_CERT-2/ca.pem"] == "" {
		t.Fatal(places, m.Files)
	}
}

func TestTheTestJarIsNotTheApplication(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"app-1.0.jar", "app-1.0-test-sources.jar", "app-1.0-tests.jar"} {
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := latestJar(dir); err != nil || filepath.Base(got) != "app-1.0.jar" {
		t.Fatal(got, err)
	}
}

func TestAServiceWaitsForWhatIsBehindAVirtualOne(t *testing.T) {
	e := fixture(t)
	e.Manifest.Components = map[string]Component{
		"api":      {Group: "sample", Service: "api"},
		"payments": {Kind: "virtual", ServedBy: "mock"},
		"mock":     {Group: "sample", Service: "mock"},
	}
	var ups []string
	e.Run = func(_ context.Context, _ string, _ map[string]string, _ io.Reader, args ...string) ([]byte, error) {
		if slices.Contains(args, "up") {
			ups = append(ups, args[len(args)-1])
		}
		return nil, nil
	}
	items := []Planned{{Name: "api", Kind: "service", Compose: "sample/api", Requires: []string{"payments"}}, {Name: "mock", Kind: "service", Compose: "sample/mock"}}
	run := func() error {
		return e.startWaves(t.Context(), items, map[string]bool{"payments": true, "api": false}, &State{}, false, func(Planned) string { return "x" })
	}
	if err := run(); err != nil || !slices.Equal(ups, []string{"mock", "api"}) {
		t.Fatal(ups, err)
	}
	items[1].Requires = []string{"payments"} // and one that needs itself through it still starts
	if err := run(); err != nil {
		t.Fatal(err)
	}
}

func TestComponentsOfOneImageAreBuiltOnce(t *testing.T) {
	e := fixture(t)
	e.Manifest.Components = map[string]Component{"web": {Image: "shop/app", Build: &Build{}}, "worker": {Image: "shop/app", Build: &Build{}}, "db": {Image: "db"}}
	s := State{Builds: map[string]string{"db": "k:sha256:db"}}
	for name, id := range map[string]string{"web": "sha256:1", "worker": "sha256:2"} {
		if err := e.recordBuild(&s, name, "shop/app", "key-"+name, id); err != nil {
			t.Fatal(err)
		}
	}
	_, web, _ := strings.Cut(s.Builds["web"], ":")
	_, worker, _ := strings.Cut(s.Builds["worker"], ":")
	if web != worker || !strings.HasPrefix(s.Builds["web"], "key-web:") || s.Builds["db"] != "k:sha256:db" {
		t.Fatal(s.Builds)
	}
	// edited code is not taken for the commit of the other, nor the other way round, and two builds of one edited tree are the same
	for _, step := range []struct{ name, tree, id, web, worker string }{
		{"web", "edited", "sha256:3", "sha256:3", "sha256:2"},
		{"worker", "", "sha256:4", "sha256:3", "sha256:4"},
		{"worker", "edited", "sha256:5", "sha256:5", "sha256:5"},
	} {
		if s.BuildParts == nil {
			s.BuildParts = map[string]map[string]string{}
		}
		s.BuildParts[step.name] = map[string]string{"worktree": step.tree}
		if err := e.recordBuild(&s, step.name, "shop/app", "k", step.id); err != nil {
			t.Fatal(err)
		}
		_, web, _ := strings.Cut(s.Builds["web"], ":")
		_, worker, _ := strings.Cut(s.Builds["worker"], ":")
		if web != step.web || worker != step.worker {
			t.Fatal(step, s.Builds)
		}
	}
}

func TestWhatAKeptAttemptStartedIsKnownInAnyStage(t *testing.T) {
	pending := &Plan{}
	for _, kept := range []bool{true, false} {
		if got, _ := (State{Kept: kept, Stage: "gateway healthchecks", Pending: pending}).legacyPending(); (got != nil) != kept {
			t.Error(kept, got)
		}
	}
}

func TestWhatAStoppedGatewayKeptIsRetiredLater(t *testing.T) {
	gone, used := gateway.DevstackListenerName("shop", "db"), gateway.DevstackListenerName("shop", "mq")
	p := &Plan{Project: "shop", Components: []Planned{{Name: "mq", Kind: "remote"}}}
	running := gateway.DevstackListenerName("shop", "soap") // of a stop that failed: it is still used
	s := State{Orphans: []string{gone, used, running}, Applied: &Plan{Project: "shop", Components: []Planned{{Name: "soap", Kind: "remote"}}}}
	e := fixture(t)
	fail := true
	var applied gateway.Command
	e.Gateway = func(_ context.Context, _ Engine, cmd gateway.Command) (json.RawMessage, error) {
		if fail {
			return nil, errors.New("not yet")
		}
		if cmd.Action == "apply" {
			applied = cmd
		}
		return json.Marshal(map[string]*gateway.DevstackListener{gone: {Port: 1}})
	}
	if e.retireOrphans(t.Context(), &s, p); len(s.Orphans) != 3 {
		t.Fatal("forgotten without retiring them")
	}
	fail = false
	e.retireOrphans(t.Context(), &s, p)
	if after, ok := applied.After[gone]; !ok || after != nil || len(applied.After) != 1 || applied.Before[gone].Port != 1 || !slices.Equal(s.Orphans, []string{used, running}) {
		t.Fatal(applied, s.Orphans) // a rollback may put them back: they are forgotten only with a new selection
	}
	if err := e.recordSelection(t.Context(), &s, p, ""); err != nil || len(s.Orphans) != 0 {
		t.Fatal(err, s.Orphans)
	}
}
