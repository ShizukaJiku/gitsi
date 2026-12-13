package devstack

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAvailableDebugPort(t *testing.T) {
	t.Run("automatic", func(t *testing.T) {
		port, err := availableDebugPort(0, 0)
		if err != nil || port < 1 || port > 65535 {
			t.Fatalf("availableDebugPort = %d, %v", port, err)
		}
	})
	t.Run("requested free port", func(t *testing.T) {
		listener, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		port := listener.Addr().(*net.TCPAddr).Port
		listener.Close()
		got, err := availableDebugPort(port, 0)
		if err != nil || got != port {
			t.Fatalf("availableDebugPort = %d, %v; want %d", got, err, port)
		}
	})
	t.Run("requested busy port", func(t *testing.T) {
		listener, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer listener.Close()
		port := listener.Addr().(*net.TCPAddr).Port
		if _, err := availableDebugPort(port, 0); err == nil || !strings.Contains(err.Error(), "allocate debugger loopback port") {
			t.Fatalf("busy port error = %v", err)
		}
	})
	for _, port := range []int{-1, 65536} {
		if _, err := availableDebugPort(port, 0); err == nil {
			t.Errorf("accepted invalid port %d", port)
		}
	}
	if got, err := availableDebugPort(40123, 40123); got != 40123 || err != nil {
		t.Fatalf("same held port = %d, %v", got, err)
	}
}

func TestConfigureJVM(t *testing.T) {
	managed := jdwpOption
	t.Run("enable", func(t *testing.T) {
		service := map[string]json.RawMessage{"environment": json.RawMessage(`{"JAVA_OPTS":"-Xmx1g"}`), "ports": json.RawMessage(`[{"published":"8080","target":8080}]`)}
		if err := configureJVM(service, 0, 40123); err != nil {
			t.Fatal(err)
		}
		var env map[string]string
		var ports []map[string]any
		if err := json.Unmarshal(service["environment"], &env); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(service["ports"], &ports); err != nil {
			t.Fatal(err)
		}
		if env["JAVA_OPTS"] != "-Xmx1g "+managed || len(ports) != 2 || ports[1]["published"] != "40123" || ports[1]["host_ip"] != "127.0.0.1" {
			t.Fatalf("environment=%v ports=%v", env, ports)
		}
	})
	t.Run("disable while preserving unrelated settings", func(t *testing.T) {
		service := map[string]json.RawMessage{
			"environment": json.RawMessage(`{"JAVA_OPTS":"-Xmx1g ` + managed + `","JAVA_TOOL_OPTIONS":"-Dsafe=true"}`),
			"ports":       json.RawMessage(`[{"host_ip":"127.0.0.1","published":"40123","target":5005},{"published":"8080","target":8080}]`),
		}
		if err := configureJVM(service, 40123, 0); err != nil {
			t.Fatal(err)
		}
		var env map[string]string
		var ports []map[string]any
		_ = json.Unmarshal(service["environment"], &env)
		_ = json.Unmarshal(service["ports"], &ports)
		if env["JAVA_OPTS"] != "-Xmx1g" || env["JAVA_TOOL_OPTIONS"] != "-Dsafe=true" || len(ports) != 1 || ports[0]["target"] != float64(8080) {
			t.Fatalf("environment=%v ports=%v", env, ports)
		}
	})
	t.Run("remove empty ports", func(t *testing.T) {
		service := map[string]json.RawMessage{"environment": json.RawMessage(`{"JAVA_OPTS":"` + managed + `"}`), "ports": json.RawMessage(`[{"host_ip":"127.0.0.1","published":"40123","target":5005}]`)}
		if err := configureJVM(service, 40123, 0); err != nil {
			t.Fatal(err)
		}
		if _, exists := service["ports"]; exists {
			t.Fatalf("empty ports were retained: %s", service["ports"])
		}
	})
	for name, service := range map[string]map[string]json.RawMessage{
		"bad environment":                {"environment": json.RawMessage(`not-json`)},
		"bad ports":                      {"ports": json.RawMessage(`not-json`)},
		"bad java opts":                  {"environment": json.RawMessage(`{"JAVA_OPTS":3}`)},
		"managed option missing":         {"environment": json.RawMessage(`{"JAVA_OPTS":"-Xmx1g"}`)},
		"managed option is not owned":    {"environment": json.RawMessage(`{"JAVA_OPTS":"-Xmx1g"}`)},
		"java opts has user debugger":    {"environment": json.RawMessage(`{"JAVA_OPTS":"-agentlib:jdwp=other"}`)},
		"tool options has user debugger": {"environment": json.RawMessage(`{"JAVA_TOOL_OPTIONS":"-agentlib:jdwp=other"}`)},
		"jdk options has user debugger":  {"environment": json.RawMessage(`{"JDK_JAVA_OPTIONS":"-agentlib:jdwp=other"}`)},
	} {
		t.Run(name, func(t *testing.T) {
			from, to := 0, 40123
			if name == "managed option missing" || name == "managed option is not owned" {
				from, to = 40123, 40234
			}
			if err := configureJVM(service, from, to); err == nil {
				t.Fatal("invalid JVM configuration was accepted")
			}
		})
	}
	service := map[string]json.RawMessage{}
	if err := configureJVM(service, 0, 40123); err != nil {
		t.Fatal(err)
	}
}

func TestRetainDevelopment(t *testing.T) {
	manifest := Manifest{Components: map[string]Component{"api": {Group: "sample", Service: "api", Kind: "service", Repo: "api", Image: "fixture/api", Debug: "jvm"}}}
	item := Planned{Name: "api", Kind: "service", Repo: "api", Image: "fixture/api"}
	version := ServiceVersion{Commit: strings.Repeat("a", 40), Hold: true, DebugPort: 40123}
	applied := &Plan{Environment: "local", Components: []Planned{item}, Services: map[string]ServiceVersion{"api": version}}
	next := Plan{Environment: "local", Components: []Planned{item}}
	e := Engine{Manifest: manifest}
	if err := e.retainDevelopment(&next, applied, e); err != nil || next.Services["api"] != version {
		t.Fatalf("held service not retained: %#v, %v", next.Services, err)
	}
	for name, tc := range map[string]struct {
		next      Plan
		applied   *Plan
		worktrees map[string]string
		debug     string
		wantError bool
	}{
		"no applied plan":       {next: next},
		"different environment": {next: Plan{Environment: "dev", Components: []Planned{item}}, applied: applied},
		"not held":              {next: next, applied: &Plan{Environment: "local", Components: []Planned{item}, Services: map[string]ServiceVersion{"api": {}}}},
		"explicit worktree replaces held service": {next: next, applied: applied, worktrees: map[string]string{"api": "C:/work/api"}},
		"changed manifest identity":               {next: Plan{Environment: "local", Components: []Planned{{Name: "api", Kind: "service", Repo: "api", Image: "changed"}}}, applied: applied, wantError: true},
		"debug metadata on non-jvm":               {next: next, applied: applied, debug: "", wantError: true},
	} {
		t.Run(name, func(t *testing.T) {
			engine := Engine{Manifest: manifest, Worktrees: tc.worktrees}
			if tc.debug != "" {
				engine.Manifest.Components["api"] = Component{Group: "sample", Service: "api", Kind: "service", Repo: "api", Image: "fixture/api", Debug: tc.debug}
			} else if name == "debug metadata on non-jvm" {
				engine.Manifest.Components["api"] = Component{Group: "sample", Service: "api", Kind: "service", Repo: "api", Image: "fixture/api"}
			}
			plan := tc.next
			if len(plan.Components) == 0 && tc.applied != nil {
				plan = Plan{Environment: "local", Components: []Planned{item}}
			}
			err := engine.retainDevelopment(&plan, tc.applied, e)
			if (err != nil) != tc.wantError {
				t.Fatalf("retainDevelopment error = %v", err)
			}
		})
	}
}

func TestValidateHeldImages(t *testing.T) {
	item := Planned{Name: "api", Kind: "service", Compose: "sample/api", Image: "fixture/api"}
	plan := Plan{Components: []Planned{item}, Services: map[string]ServiceVersion{"api": {Hold: true}}}
	identity := "example-sample/api"
	change := &transition{Images: map[string]runningImage{identity: {ID: "sha256:kept"}}}
	newEngine := func(run func(context.Context, string, map[string]string, io.Reader, ...string) ([]byte, error)) Engine {
		return Engine{Source: ".", Manifest: Manifest{Project: "example", Compose: map[string]Group{"sample": {}}, Components: map[string]Component{"api": {Group: "sample", Service: "api", Kind: "service", Image: "fixture/api"}}}, Run: run}
	}
	valid := newEngine(func(_ context.Context, _ string, _ map[string]string, _ io.Reader, _ ...string) ([]byte, error) {
		return []byte("sha256:kept\n"), nil
	})
	if err := valid.validateHeldImages(t.Context(), plan, change); err != nil {
		t.Fatal(err)
	}
	for name, run := range map[string]func(context.Context, string, map[string]string, io.Reader, ...string) ([]byte, error){
		"missing image": func(context.Context, string, map[string]string, io.Reader, ...string) ([]byte, error) {
			return nil, nil
		},
		"changed image": func(context.Context, string, map[string]string, io.Reader, ...string) ([]byte, error) {
			return []byte("sha256:changed"), nil
		},
		"inspect failed": func(context.Context, string, map[string]string, io.Reader, ...string) ([]byte, error) {
			return nil, errors.New("docker failed")
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := newEngine(run)
			if err := e.validateHeldImages(t.Context(), plan, change); err == nil {
				t.Fatal("held image mismatch was accepted")
			}
		})
	}
	missing := newEngine(valid.Run)
	if err := missing.validateHeldImages(t.Context(), plan, &transition{Images: map[string]runningImage{}}); err == nil {
		t.Fatal("an unrecorded held image was accepted")
	}
	plan.Services["api"] = ServiceVersion{}
	if err := valid.validateHeldImages(t.Context(), plan, nil); err != nil {
		t.Fatalf("an unheld service must not be inspected: %v", err)
	}
}

func TestAppliedSources(t *testing.T) {
	work := t.TempDir()
	e := Engine{Work: work}
	if _, err := e.appliedSources(State{effective: "effective-a"}); err == nil || !strings.Contains(err.Error(), "run up once") {
		t.Fatalf("missing baseline error = %v", err)
	}
	path := filepath.Join(work, "effective-a", buildSourcesFile)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := e.appliedSources(State{effective: "effective-a"}); err == nil {
		t.Fatal("malformed baseline was accepted")
	}
	baseline := appliedBuildSources{Inputs: map[string]string{"api": "digest"}}
	raw, _ := json.Marshal(baseline)
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := e.appliedSources(State{effective: "effective-a"})
	if err != nil || got.Inputs["api"] != "digest" {
		t.Fatalf("baseline = %#v, %v", got, err)
	}
}

func TestDevelopRejectsMissingApplicationAndStaleServices(t *testing.T) {
	t.Run("not applied", func(t *testing.T) {
		e := fixture(t)
		if _, err := e.Develop(t.Context(), Development{Action: "debug"}); err == nil || !strings.Contains(err.Error(), "apply the devstack") {
			t.Fatalf("Develop error=%v", err)
		}
	})
	t.Run("missing baseline", func(t *testing.T) {
		e := fixture(t)
		if err := os.MkdirAll(e.Work, 0700); err != nil {
			t.Fatal(err)
		}
		s := diskState{State: State{Applied: &Plan{Environment: "local"}}, Source: e.Source, Effective: "eff"}
		raw, _ := json.Marshal(s)
		if err := os.WriteFile(filepath.Join(e.Work, "state.json"), raw, 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := e.Develop(t.Context(), Development{}); err == nil || !strings.Contains(err.Error(), "run up once") {
			t.Fatalf("Develop error=%v", err)
		}
	})
	t.Run("service no longer applied", func(t *testing.T) {
		e := fixture(t)
		if err := os.MkdirAll(filepath.Join(e.Work, "eff"), 0700); err != nil {
			t.Fatal(err)
		}
		baseline := appliedBuildSources{Manifest: e.Manifest, Inputs: map[string]string{}}
		raw, _ := json.Marshal(baseline)
		if err := os.WriteFile(filepath.Join(e.Work, "eff", buildSourcesFile), raw, 0600); err != nil {
			t.Fatal(err)
		}
		disk := diskState{State: State{Applied: &Plan{Environment: "local"}}, Source: e.Source, Effective: "eff"}
		raw, _ = json.Marshal(disk)
		if err := os.WriteFile(filepath.Join(e.Work, "state.json"), raw, 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := e.Develop(t.Context(), Development{Action: "undo", Service: "gone"}); err == nil || !strings.Contains(err.Error(), "no longer in the applied selection") {
			t.Fatalf("Develop error=%v", err)
		}
	})
}

func TestScopesGeneratedAndRouteRows(t *testing.T) {
	m := Manifest{Components: map[string]Component{"api": {Group: "app", Service: "api", Required: []string{"SHARED", "HUB_ONLY"}}}, Compose: map[string]Group{"app": {}}, Environments: map[string]Environment{"edge": {Required: map[string][]string{"api": {"ENV_REQUIRED"}}, Targets: map[string]Target{"db": {AddressVar: "DB_ADDR", Help: map[string]string{"DB_USER": "database user"}, Check: &TargetCheck{TLSNameVar: "SHARED", PathVar: "DB_PATH"}, Bindings: map[string]Binding{"api": {Env: map[string]string{"DB_ADDR": "gateway:5432", "DB_USER": "reader"}, Volumes: []string{"/run/db.sock"}}}}}}}, Routing: &Routing{Routes: map[string]Route{"db": {TLSNameVar: "SHARED"}}}}
	scopes := m.KeyScope("edge")
	for key, want := range map[string]Scope{"DB_ADDR": ScopeEdge, "DB_PATH": ScopeEdge, "SHARED": ScopeBoth, "HUB_ONLY": ScopeHub, "ENV_REQUIRED": ScopeHub} {
		if scopes[key] != want {
			t.Errorf("scope %s=%s want %s", key, scopes[key], want)
		}
	}
	if help := m.KeyHelp("edge"); help["DB_USER"] != "database user" {
		t.Fatalf("help=%v", help)
	}
	e := Engine{Manifest: m, Env: "edge", Private: map[string]string{"HUB_ONLY": " yes ", "DB_ADDR": "secret"}}
	keys := e.HubKeys(Plan{Components: []Planned{{Name: "api", Values: []string{"required:HUB_ONLY", "required:SHARED", "required:ENV_REQUIRED", "required:UNKNOWN"}}}})
	if !keys["HUB_ONLY"] || keys["SHARED"] || keys["ENV_REQUIRED"] || keys["UNKNOWN"] {
		t.Fatalf("hub keys=%v", keys)
	}
	generated := e.Generated()["app"]
	var parsed struct {
		Services map[string]struct {
			Environment map[string]string `json:"environment"`
			Volumes     []string          `json:"volumes"`
		} `json:"services"`
	}
	if err := json.Unmarshal([]byte(generated), &parsed); err != nil {
		t.Fatal(err)
	}
	api := parsed.Services["api"]
	if api.Environment["DB_ADDR"] != "gateway:5432" || api.Environment["DB_USER"] != "reader" || len(api.Volumes) != 1 {
		t.Fatalf("generated override=%s", generated)
	}
	selected := DestinationRow{Destination: "db", ServedBy: "database", Selected: true}
	if !strings.Contains(selected.String(), "selected") {
		t.Fatal(selected.String())
	}
	notSelected := DestinationRow{Destination: "db", ServedBy: "database"}
	if !strings.Contains(notSelected.String(), "NOT selected") {
		t.Fatal(notSelected.String())
	}
	route := RouteRow{Destination: "db", Consumer: "api", Name: "db.internal", Resolves: "100.64.0.1"}
	if got := route.String(); !strings.Contains(got, "db <- api") || !strings.Contains(got, "100.64.0.1") {
		t.Fatal(got)
	}
}

func TestBlockingFinding(t *testing.T) {
	finding := BlockingFinding("hub", errors.New("missing docker"))
	if finding.Level != "blocking" || finding.Side != "hub" || !strings.Contains(finding.Message, "missing docker") {
		t.Fatalf("finding=%#v", finding)
	}
	if !Blocks([]Finding{finding}) || Blocks([]Finding{{Level: "warning"}}) {
		t.Fatal("Blocks did not classify findings")
	}
}
