package devstack

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPrepareStopsAtSetupAndSnapshotFailures(t *testing.T) {
	t.Run("setup command fails", func(t *testing.T) {
		e := fixture(t)
		p, err := e.Resolve(t.Context(), []string{"api"})
		if err != nil {
			t.Fatal(err)
		}
		e.Manifest.Setup = []Step{{Command: []string{"fail"}}}
		e.Run = func(context.Context, string, map[string]string, io.Reader, ...string) ([]byte, error) {
			return nil, errors.New("setup failed")
		}
		if err := e.prepare(context.Background(), &p, []string{"api"}, e, &State{}); err == nil || !strings.Contains(err.Error(), "setup failed") {
			t.Fatalf("prepare setup error = %v", err)
		}
	})

	t.Run("effective Compose snapshot fails", func(t *testing.T) {
		e := fixture(t)
		if err := os.MkdirAll(e.Work, 0o700); err != nil {
			t.Fatal(err)
		}
		p, err := e.Resolve(t.Context(), []string{"api"})
		if err != nil {
			t.Fatal(err)
		}
		e.Run = func(_ context.Context, _ string, _ map[string]string, _ io.Reader, args ...string) ([]byte, error) {
			if strings.Contains(strings.Join(args, " "), " config ") || strings.HasSuffix(strings.Join(args, " "), " config") {
				return nil, errors.New("compose config failed")
			}
			return nil, nil
		}
		state := State{change: &transition{}}
		if err := e.prepare(context.Background(), &p, []string{"api"}, e, &state); err == nil || !strings.Contains(err.Error(), "compose config failed") {
			t.Fatalf("prepare snapshot error = %v", err)
		}
	})
}

func TestStopReturnsPlanAndRoutingValueErrors(t *testing.T) {
	t.Run("cannot load the recorded hub plan", func(t *testing.T) {
		e := fixture(t)
		e.Manifest.Mode = "hub"
		state := State{Applied: &Plan{Environment: e.Env}, Source: filepath.Join(t.TempDir(), "missing-source")}
		if err := e.save(&state); err != nil {
			t.Fatal(err)
		}
		if _, err := e.Stop(context.Background(), nil); err == nil {
			t.Fatal("Stop accepted an applied plan whose recorded source cannot be read")
		}
	})

	t.Run("retained proxy needs valid private values", func(t *testing.T) {
		e := fixture(t)
		e.Manifest.Routing = &Routing{Proxy: "db"}
		env := e.Manifest.Environments[e.Env]
		env.Private = "private.json"
		e.Manifest.Environments[e.Env] = env
		if err := os.MkdirAll(e.Work, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(e.Work, env.Private), []byte("{"), 0o600); err != nil {
			t.Fatal(err)
		}
		state := State{
			Applied: &Plan{Environment: e.Env, Requested: []string{"db", "api"}},
			Source:  e.Source, effective: "missing-effective-snapshot",
		}
		if err := e.save(&state); err != nil {
			t.Fatal(err)
		}
		if _, err := e.Stop(context.Background(), []string{"api"}); err == nil || !strings.Contains(err.Error(), "private values file") {
			t.Fatalf("Stop routing values error = %v", err)
		}
	})
}

func TestStopClearsRoutingAfterLastSelection(t *testing.T) {
	e := fixture(t)
	e.Manifest.Routing = &Routing{
		Proxy: "db", Address: "private-gateway",
		Routes: map[string]Route{"db": {Listen: 18080, Local: "db:5432"}},
	}
	if err := e.initRoutes(); err != nil {
		t.Fatal(err)
	}
	plan, err := e.Resolve(t.Context(), []string{"api"})
	if err != nil {
		t.Fatal(err)
	}
	state := State{Applied: &plan, Source: e.Source}
	if err := e.save(&state); err != nil {
		t.Fatal(err)
	}
	stopped, err := e.Stop(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if stopped.Applied != nil {
		t.Fatalf("Stop retained the selection: %#v", stopped.Applied)
	}
	if _, err := os.Stat(e.routesMarker()); !os.IsNotExist(err) {
		t.Fatalf("route marker still exists, stat error = %v", err)
	}
}

func TestPartialStopCarriesForwardServiceAndWorktreeVersions(t *testing.T) {
	e := fixture(t)
	worker := e.Manifest.Components["worker"]
	worker.Repo = "app"
	e.Manifest.Components["worker"] = worker
	plan, err := e.Resolve(t.Context(), []string{"api", "worker"})
	if err != nil {
		t.Fatal(err)
	}
	service := ServiceVersion{Commit: "service-commit", Branch: "service-branch"}
	worktree := WorktreeVersion{Commit: "worktree-commit", Branch: "worktree-branch", Digest: "digest"}
	plan.Services = map[string]ServiceVersion{"worker": service}
	plan.Worktrees = map[string]WorktreeVersion{"app": worktree}
	state := State{Applied: &plan, Source: e.Source}
	if err := e.save(&state); err != nil {
		t.Fatal(err)
	}
	stopped, err := e.Stop(t.Context(), []string{"api"})
	if err != nil {
		t.Fatal(err)
	}
	if stopped.Applied == nil || len(stopped.Applied.Components) != 2 || stopped.Applied.Components[1].Name != "worker" {
		t.Fatalf("partial stop did not retain worker: %#v", stopped.Applied)
	}
	if got := stopped.Applied.Services["worker"]; got != service {
		t.Errorf("retained service version = %#v, want %#v", got, service)
	}
	if got := stopped.Applied.Worktrees["app"]; got != worktree {
		t.Errorf("retained worktree version = %#v, want %#v", got, worktree)
	}
	if got := stopped.Applied.Components[1].Branch; got != worktree.Branch {
		t.Errorf("retained component branch = %q, want %q", got, worktree.Branch)
	}
}
