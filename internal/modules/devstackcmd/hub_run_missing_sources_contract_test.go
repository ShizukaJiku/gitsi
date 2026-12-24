package devstackcmd

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/devstack"
	"github.com/ShizukaJiku/gitsi/internal/hubop"
	"github.com/ShizukaJiku/gitsi/internal/mailbox"
	"github.com/ShizukaJiku/gitsi/internal/module"
)

func TestHubRunReportsMissingHubSourcesAndPrivateRegistration(t *testing.T) {
	root := t.TempDir()
	t.Setenv("GITSI_DEVSTACK_HOME", root)
	t.Setenv("DOCKER_CONFIG", t.TempDir())
	cfg := config.Default()
	cfg.Role = config.RoleHub
	cfg.Home = root
	env := &module.Env{Config: cfg}

	for _, tc := range []struct {
		name string
		verb string
		req  request
		want string
	}{
		{name: "config without a registered project", verb: "config", req: request{Project: "shop", Environment: "dev"}, want: "no project shop is registered"},
		{name: "doctor without a registered project", verb: "doctor", req: request{Project: "shop", Environment: "dev"}, want: "no project shop is registered"},
		{name: "setvalues without a registered project", verb: "setvalues", req: request{Project: "shop", Environment: "dev", Values: map[string]string{"APP_TOKEN": "secret"}}, want: "no project shop is registered"},
		{name: "missing pinned revision", verb: "plan", req: request{Project: "shop", Environment: "dev", Revision: "0123456789abcdef"}, want: "revision"},
		{name: "missing plan bundle", verb: "plan", req: request{Project: "shop", Environment: "dev", Item: "0123456789abcdef"}, want: "does not exist"},
		{name: "missing install bundle", verb: "up", req: request{Project: "shop", Environment: "dev", Item: "0123456789abcdef"}, want: "does not exist"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := json.Marshal(tc.req)
			if err != nil {
				t.Fatal(err)
			}
			_, err = hubRun(context.Background(), env, tc.verb, raw, func(hubop.Event) {})
			if err == nil || !strings.Contains(strings.ToLower(err.Error()), strings.ToLower(tc.want)) {
				t.Fatalf("hubRun %s error = %v, want %q", tc.verb, err, tc.want)
			}
		})
	}

	t.Run("corrupt status file", func(t *testing.T) {
		work := filepath.Join(root, "shop")
		if err := os.MkdirAll(work, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(work, "state.json"), []byte("{"), 0o600); err != nil {
			t.Fatal(err)
		}
		raw, _ := json.Marshal(request{Project: "shop", Environment: "dev"})
		if _, err := hubRun(context.Background(), env, "status", raw, func(hubop.Event) {}); err == nil {
			t.Fatal("corrupt state was accepted")
		}
		for _, verb := range []string{"stop", "recover"} {
			if _, err := hubRun(context.Background(), env, verb, raw, func(hubop.Event) {}); err == nil {
				t.Fatalf("%s accepted corrupt state", verb)
			}
		}
	})
}

func TestHubRunPlansAnUploadedBundle(t *testing.T) {
	root := t.TempDir()
	t.Setenv("GITSI_DEVSTACK_HOME", root)
	t.Setenv("DOCKER_CONFIG", t.TempDir())
	source := filepath.Join(t.TempDir(), "devstack.yml")
	const content = `{"x-devstack":{"version":1,"project":"shop","mode":"hub","environments":{"dev":{}},"components":{"api":{"kind":"virtual"}},"selections":{"default":["api"]}}}`
	if err := os.WriteFile(source, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	manifest, err := devstack.Read(t.Context(), nil, source)
	if err != nil {
		t.Fatal(err)
	}
	store := &mailbox.Store{Root: filepath.Join(root, "mailbox")}
	fake := &hubFake{}
	uploader, _, _ := edgeEnv(fake)
	uploader.Transport = bundleTransport{hubFake: fake, store: store}
	id, err := sendBundle(t.Context(), uploader, source, manifest, true)
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.Role, cfg.Home = config.RoleHub, root
	raw, err := json.Marshal(request{Project: "shop", Environment: "dev", Roots: []string{"api"}, Item: id})
	if err != nil {
		t.Fatal(err)
	}
	got, err := hubRun(t.Context(), &module.Env{Config: cfg}, "plan", raw, func(hubop.Event) {})
	if err != nil {
		t.Fatal(err)
	}
	plan, ok := got.(devstack.Plan)
	if !ok || plan.Project != "shop" || len(plan.Components) != 1 || plan.Components[0].Name != "api" {
		t.Fatalf("uploaded bundle plan = %#v (%T)", got, got)
	}
}

func TestHubRunAppliesRegisteredVirtualProjectAndEmitsStages(t *testing.T) {
	root := t.TempDir()
	t.Setenv("GITSI_DEVSTACK_HOME", root)
	t.Setenv("DOCKER_CONFIG", t.TempDir())
	work := filepath.Join(root, "shop")
	if err := os.MkdirAll(work, 0o700); err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(t.TempDir(), "devstack.yml")
	const content = `{"x-devstack":{"version":1,"project":"shop","mode":"hub","environments":{"dev":{}},"components":{"api":{"kind":"virtual"}},"selections":{"default":["api"]}}}`
	if err := os.WriteFile(source, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	manifest, err := devstack.Read(t.Context(), nil, source)
	if err != nil {
		t.Fatal(err)
	}
	registration, err := devstack.RegisterProject(work, source, manifest)
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.Role, cfg.Home = config.RoleHub, root
	raw, err := json.Marshal(request{Project: "shop", Environment: "dev", Revision: registration.Digest, Roots: []string{"api"}})
	if err != nil {
		t.Fatal(err)
	}
	var events []hubop.Event
	got, err := hubRun(t.Context(), &module.Env{Config: cfg}, "up", raw, func(event hubop.Event) { events = append(events, event) })
	if err != nil {
		t.Fatal(err)
	}
	state, ok := got.(devstack.State)
	if !ok || state.Applied == nil || state.Applied.Environment != "dev" {
		t.Fatalf("hub apply result = %#v (%T)", got, got)
	}
	if len(events) == 0 || !slices.ContainsFunc(events, func(event hubop.Event) bool { return event.Type == "stage" }) {
		t.Fatalf("hub apply stage events = %+v", events)
	}
}
