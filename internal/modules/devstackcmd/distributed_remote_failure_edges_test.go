package devstackcmd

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

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/devstack"
	"github.com/ShizukaJiku/gitsi/internal/hubop"
	"github.com/ShizukaJiku/gitsi/internal/mailbox"
	"github.com/ShizukaJiku/gitsi/internal/module"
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
				devstack.Engine{Env: "dev", Manifest: devstack.Manifest{Project: "shop"}}, nil, false, fixMode{}, updateMode{}, false, false, false)
			if err == nil || !strings.Contains(err.Error(), want.Error()) {
				t.Fatalf("distributed %s error = %v", tc.verb, err)
			}
			if h.calls[len(h.calls)-1] != tc.call {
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
			err := (mod{}).distributed(t.Context(), env, verb, "", revision, engine, []string{"missing"}, false, fixMode{}, updateMode{}, false, false, false)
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
	err = (mod{}).distributed(t.Context(), env, "plan", source, "", devstack.Engine{Env: "dev", Manifest: manifest}, []string{"api"}, false, fixMode{}, updateMode{}, false, false, false)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(h.calls, []string{"devstack.status", "devstack.plan"}) {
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
	err = (mod{}).distributed(t.Context(), env, "up", source, "", devstack.Engine{Env: "local", Manifest: manifest}, []string{"api"}, false, fixMode{}, updateMode{}, false, false, false)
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

// The mirror sync already asks the origin of every repository, several at a time and with a counter. Asking before it too, one by
// one, cost minutes over a VPN without showing anything.
func TestDistributedUpAsksTheOriginOnlyInTheMirrorSync(t *testing.T) {
	t.Setenv("GITSI_GATEWAY_DIR", t.TempDir())
	source := filepath.Join(t.TempDir(), "devstack.yml")
	const content = `{"services":{"api":{"image":"api"}},"x-devstack":{"version":1,"project":"shop","mode":"hub","environments":{"dev":{}},"compose":{"apps":{"files":["devstack.yml"]}},"repositories":{"api-repo":{"origin":"https://example.com/api.git","branch":"main"}},"components":{"api":{"kind":"service","group":"apps","service":"api","image":"api","repo":"api-repo","build":{"command":["build"]}}},"selections":{"default":["api"]}}}`
	if err := os.WriteFile(source, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	manifest, err := devstack.Read(t.Context(), func(context.Context, string, map[string]string, io.Reader, ...string) ([]byte, error) {
		return []byte(content), nil
	}, source)
	if err != nil {
		t.Fatal(err)
	}
	commit := strings.Repeat("a", 40)
	h := &hubFake{ops: map[string]hubop.Handler{
		"devstack.recover": answer(devstack.State{Stage: "idle"}),
		"devstack.check":   answer(nil),
		"devstack.up": func(_ context.Context, raw json.RawMessage, _ func(hubop.Event)) (any, error) {
			var req request
			if err := json.Unmarshal(raw, &req); err != nil {
				return nil, err
			}
			if req.Versions["api-repo"] != commit {
				t.Errorf("the hub must deploy the commit the sync confirmed: %v", req.Versions)
			}
			return devstack.State{Stage: "ready", Applied: &devstack.Plan{Project: "shop", Environment: "dev", Requested: []string{"api"}}}, nil
		},
	}}
	env, _, _ := edgeEnv(h)
	env.Quiet = true
	env.Config.Policy.Audit = false
	env.Transport = bundleTransport{hubFake: h, store: &mailbox.Store{Root: t.TempDir()}}
	run := func(_ context.Context, _ string, _ map[string]string, _ io.Reader, argv ...string) ([]byte, error) {
		if slices.Contains(argv, "ls-remote") {
			t.Errorf("the origin was asked outside the sync: %v", argv)
			return []byte(commit + "\trefs/heads/main\n"), nil
		}
		return []byte(content), nil
	}
	synced := 0
	m := mod{sync: func(_ context.Context, _ *module.Env, repos []config.MirrorRepo) (map[string]string, error) {
		synced += len(repos)
		return map[string]string{"api-repo": commit}, nil
	}}
	if err := m.distributed(t.Context(), env, "up", source, "", devstack.Engine{Env: "dev", Manifest: manifest, Run: run}, []string{"api"}, false, fixMode{}, updateMode{}, false, false, false); err != nil {
		t.Fatal(err)
	}
	if synced != 1 {
		t.Errorf("repositories synchronized: %d", synced)
	}
}

// A project given with --manifest is checked by the hub too: it gets a copy, and an older hub that ignores it is said first.
func TestDoctorSendsTheHubAProjectThatIsNotRegistered(t *testing.T) {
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
	for _, c := range []struct {
		name   string
		bundle bool
		first  string
	}{{"current hub", true, "On the hub: undefined network"}, {"older hub", false, "The hub was NOT checked"}} {
		t.Run(c.name, func(t *testing.T) {
			h := &hubFake{ops: map[string]hubop.Handler{
				"devstack.status": answer(devstack.State{Stage: "idle"}),
				"devstack.doctor": func(_ context.Context, raw json.RawMessage, _ func(hubop.Event)) (any, error) {
					var req request
					if err := json.Unmarshal(raw, &req); err != nil || req.Item == "" || req.Revision != "" {
						t.Errorf("doctor request = %+v %v", req, err)
					}
					return map[string]any{"bundle": c.bundle, "findings": []devstack.Finding{{Side: "hub", Level: "blocking", Message: "undefined network"}}}, nil
				},
			}}
			env, stdout, _ := edgeEnv(h)
			env.Quiet, env.Config.Policy.Audit, env.Config.Policy.AllowSend = true, false, true
			env.Transport = bundleTransport{hubFake: h, store: &mailbox.Store{Root: t.TempDir()}}
			err := (mod{}).distributed(t.Context(), env, "doctor", source, "", devstack.Engine{Env: "dev", Manifest: manifest}, []string{"api"}, false, fixMode{}, updateMode{}, false, false, false)
			if (err != nil) != c.bundle || !strings.HasPrefix(stdout.String(), c.first) {
				t.Fatalf("%v\n%s", err, stdout)
			}
		})
	}
}

// With send off nothing leaves the machine, and what the hub lacks does not stop the edge from storing its own values.
func TestDoctorOfAProjectNotRegisteredKeepsToThisMachine(t *testing.T) {
	t.Setenv("GITSI_GATEWAY_DIR", t.TempDir())
	source := filepath.Join(t.TempDir(), "devstack.yml")
	const content = `{"x-devstack":{"version":1,"project":"shop","mode":"hub","compose":{"g":{"files":["compose.yml"]}},"routing":{"proxy":"proxy","routes":{}},"environments":{"dev":{"targets":{"db":{"address_var":"DB_ADDR","port":19001}}}},"components":{"api":{"kind":"virtual","requires":["db"]},"db":{"kind":"virtual"},"proxy":{"kind":"infra","group":"g","service":"proxy"}},"selections":{"default":["api"]}}}`
	if err := os.WriteFile(source, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(filepath.Dir(source), "compose.yml"), []byte(`{"services":{"proxy":{"image":"proxy:1"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	h := &hubFake{ops: map[string]hubop.Handler{"devstack.doctor": answer(doctorReply{Bundle: true,
		Findings: []devstack.Finding{{Side: "hub", Level: "blocking", Subject: "api", Key: "DB_PASSWORD", Message: "missing"},
			{Side: "edge", Level: "blocking", Subject: "db", Key: "DB_ADDR", Message: "missing"}}}),
		"devstack.setvalues": func(context.Context, json.RawMessage, func(hubop.Event)) (any, error) {
			return nil, errors.New("no project shop is registered")
		}}}
	env, _, _ := edgeEnv(h)
	env.Quiet, env.Config.Policy.Audit, env.Config.Policy.AllowSend = true, false, true
	store := &mailbox.Store{Root: t.TempDir()}
	env.Transport = bundleTransport{hubFake: h, store: store}
	manifest, err := devstack.Read(t.Context(), nil, source)
	if err != nil {
		t.Fatal(err)
	}
	e := devstack.Engine{Env: "dev", Manifest: manifest, Work: t.TempDir()}
	values := filepath.Join(t.TempDir(), ".env")
	if err := os.WriteFile(values, []byte("DB_PASSWORD=x\nDB_ADDR=db.example.test:5432\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	findings, err := checkEdge(t.Context(), env, &e, devstack.Plan{}, request{Project: "shop"}, "", source, fixMode{file: values})
	if err != nil || !devstack.Blocks(findings) || !slices.Equal(h.calls, []string{"devstack.doctor", "devstack.setvalues", "devstack.doctor"}) || e.EdgeValue("DB_ADDR") != "db.example.test:5432" {
		t.Fatalf("%+v %v calls %v", findings, err, h.calls)
	}
	h.calls = nil
	env.Config.Policy.AllowSend = false
	findings = edgeFindings(t.Context(), env, &e, devstack.Plan{}, request{Project: "shop"}, "", source, true)
	if len(findings) != 1 || findings[0].Subject != hubUnchecked || len(h.calls) != 0 {
		t.Fatalf("%+v calls %v", findings, h.calls)
	}
}
