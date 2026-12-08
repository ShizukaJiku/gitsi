package devstack

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/gateway"
)

func TestDockerCutoverAndRecovery(t *testing.T) {
	if os.Getenv("GITSI_E2E_DEVSTACK_DOCKER") != "1" {
		t.Skip("set GITSI_E2E_DEVSTACK_DOCKER=1 to run the disposable Docker lab")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	dir := t.TempDir()
	project := fmt.Sprintf("gitsi-cutover-%x", time.Now().UnixNano())
	e := Engine{Source: dir, Work: filepath.Join(dir, "workspace"), Run: Exec, Env: "dev"}
	write := func(path, value string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, path), []byte(value), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("compose.yml", composeFixture)
	write("nginx.conf", nginxFixture)
	write("upstream.conf", upstreamFixture)
	e.Manifest = Manifest{
		Project: project, Mode: "hub",
		Compose: map[string]Group{"stack": {Name: project, Files: []string{"compose.yml"}}},
		Components: map[string]Component{
			"proxy":    {Group: "stack", Service: "proxy", Kind: "infra", Requires: []string{"upstream"}},
			"upstream": {Group: "stack", Service: "upstream", Kind: "infra"},
			"consumer": {Group: "stack", Service: "consumer", Requires: []string{"proxy", "backend"}},
			"backend":  {Kind: "virtual"},
			"bad-build": {Group: "stack", Service: "bad-build", Image: "busybox:1.37", Build: &Build{
				Command: []string{"docker", "run", "--rm", "busybox:1.37", "false"},
			}},
		},
		Environments: map[string]Environment{
			"dev":    dockerEnvironment("dev-with-$literal", 18082),
			"green":  dockerEnvironment("green", 18083),
			"broken": dockerEnvironment("broken", 18083),
			"local":  dockerEnvironment("local", 0),
		},
		Routing: &Routing{Proxy: "proxy", Address: "upstream", Routes: map[string]Route{
			"backend": {Listen: 18080, Local: "upstream:18081"},
		}},
	}
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if _, err := e.compose(cleanup, Component{Group: "stack"}, "down", "--volumes", "--remove-orphans"); err != nil {
			t.Error(err)
		}
	})
	listener := gateway.DevstackListenerName(project, "backend")
	var active *gateway.DevstackListener
	e.Gateway = func(_ context.Context, _ Engine, cmd gateway.Command) (json.RawMessage, error) {
		if cmd.Verb == "devstack-probe" {
			return nil, nil
		}
		switch cmd.Action {
		case "snapshot":
			return json.Marshal(map[string]*gateway.DevstackListener{listener: active})
		case "apply", "restore":
			active = cmd.After[listener]
			return nil, nil
		default:
			return nil, fmt.Errorf("unexpected gateway action %s", cmd.Action)
		}
	}
	apply := func(env string, port int, more ...string) (State, error) {
		e.Env = env
		e.Candidates = map[string]*gateway.DevstackListener{}
		if port != 0 {
			e.Candidates[listener] = &gateway.DevstackListener{Port: port, Network: "loopback", Edge: "fixture", Revision: uint64(port)}
		}
		return e.Apply(ctx, append([]string{"consumer"}, more...), false)
	}
	compose := func(args ...string) string {
		t.Helper()
		out, err := e.compose(ctx, Component{Group: "stack"}, args...)
		if err != nil {
			t.Fatalf("compose %v: %v", args, err)
		}
		return strings.TrimSpace(string(out))
	}
	address := ""
	assertRoute := func(want string) {
		t.Helper()
		client := &http.Client{Timeout: time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
		var got string
		for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); {
			resp, err := client.Get("http://" + address)
			if err == nil {
				raw, _ := io.ReadAll(resp.Body)
				_ = resp.Body.Close()
				got = string(raw)
				if got == want {
					return
				}
			}
			time.Sleep(100 * time.Millisecond)
		}
		t.Fatalf("routing at %s = %q, want %q", address, got, want)
	}
	mustApply := func(env string, port int) {
		t.Helper()
		if _, err := apply(env, port); err != nil {
			t.Fatal(err)
		}
	}
	mustApply("dev", 18082)
	address = compose("port", "proxy", "18080")
	assertRoute("blue")
	proxyID := compose("ps", "-q", "proxy")
	consumerID := compose("ps", "-q", "consumer")
	compose("exec", "-T", "consumer", "sh", "-c", "echo persisted > /data/marker")
	mustApply("dev", 18082)
	if got := compose("ps", "-q", "consumer"); got != consumerID {
		t.Fatalf("repeated up recreated consumer: %s -> %s", consumerID, got)
	}
	badNginx := false
	badReload := false
	e.Run = func(ctx context.Context, dir string, env map[string]string, in io.Reader, args ...string) ([]byte, error) {
		if slices.Contains(args, "--rm") && args[len(args)-1] == "false" {
			assertRoute("blue")
		}
		if slices.Contains(args, "--wait") && args[len(args)-1] == "consumer" && e.Env == "broken" {
			assertRoute("green")
		}
		if badNginx && slices.Contains(args, "nginx") && slices.Contains(args, "-t") ||
			badReload && args[len(args)-1] == "reload" {
			badNginx = false
			badReload = false
			if err := os.WriteFile(e.routesFile(), []byte("invalid_directive;\n"), 0o600); err != nil {
				return nil, err
			}
		}
		return Exec(ctx, dir, env, in, args...)
	}
	assertRestored := func(state State, err error, stage, component string) {
		t.Helper()
		if err == nil || state.Stage != stage || state.Component != component || state.Restoration != "restored" ||
			state.InProgress || state.Applied.Environment != "dev" || active == nil || active.Port != 18082 {
			t.Fatalf("expected %s recovery: state=%#v, binding=%#v, err=%v", stage, state, active, err)
		}
		assertRoute("blue")
	}
	state, err := apply("green", 18083, "bad-build")
	assertRestored(state, err, "build", "bad-build")
	if got := compose("ps", "-q", "consumer"); got != consumerID {
		t.Fatal("build failure changed the live consumer")
	}
	badNginx = true
	state, err = apply("green", 18083)
	assertRestored(state, err, "routes", "proxy")
	badReload = true
	state, err = apply("green", 18083)
	assertRestored(state, err, "routes", "proxy")
	state, err = apply("broken", 18083)
	assertRestored(state, err, "services", "consumer")
	if got := compose("exec", "-T", "consumer", "sh", "-c", "printf '%s' \"$PROFILE\""); got != "dev-with-$literal" {
		t.Fatalf("rollback did not restore the effective environment: %q", got)
	}
	mustApply("green", 18083)
	assertRoute("green")
	if compose("ps", "-q", "proxy") != proxyID || compose("ps", "-q", "consumer") == consumerID {
		t.Fatal("profile change should recreate the consumer and reuse the proxy")
	}
	if got := compose("exec", "-T", "consumer", "cat", "/data/marker"); got != "persisted" {
		t.Fatalf("named volume lost its data: %q", got)
	}
	mustApply("local", 0)
	assertRoute("local")
	if active != nil {
		t.Fatal("DEV listener remained active after returning to local")
	}
}

func dockerEnvironment(profile string, port int) Environment {
	e := Environment{Variables: map[string]string{"PROFILE": profile}}
	if port != 0 {
		e.Targets = map[string]Target{"backend": {Port: port, Protocol: "HTTP", Network: "loopback", AddressVar: "FIXTURE_ADDRESS"}}
	}
	return e
}

func TestDockerRestartsOwnedContainersAfterFailureAndStop(t *testing.T) {
	if os.Getenv("GITSI_E2E_DEVSTACK_DOCKER") != "1" {
		t.Skip("set GITSI_E2E_DEVSTACK_DOCKER=1 to run the disposable Docker lab")
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	e := fixture(t)
	project := fmt.Sprintf("gitsi-retry-lab-%x", time.Now().UnixNano())
	api := Component{Group: "sample", Service: "api"}
	e.Manifest.Project = project
	e.Manifest.Components = map[string]Component{"api": api}
	e.Run = Exec
	model := `services:
  api:
    image: busybox:1.37
    command: [sleep, '300']
    environment:
      READY: ${READY}
    healthcheck:
      test: [CMD-SHELL, 'test "$$READY" = yes']
      interval: 200ms
      retries: 2
`
	if err := os.WriteFile(filepath.Join(e.Source, "compose.yaml"), []byte(model), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if _, err := e.compose(cleanup, api, "down", "--volumes"); err != nil {
			t.Error(err)
		}
	})
	t.Setenv("READY", "no")
	roots := []string{"api"}
	if state, err := e.Apply(ctx, roots, false); err == nil || state.Restoration != "restored" {
		t.Fatalf("first apply returned %v with restoration %q", err, state.Restoration)
	}
	t.Setenv("READY", "yes")
	if _, err := e.Apply(ctx, roots, false); err != nil {
		t.Fatalf("retry after rollback: %v", err)
	}
	if _, err := e.Stop(ctx, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Apply(ctx, roots, false); err != nil {
		t.Fatalf("restart after stop: %v", err)
	}
}

func TestDockerBuildsHubWorktree(t *testing.T) {
	if os.Getenv("GITSI_E2E_DEVSTACK_DOCKER") != "1" {
		t.Skip("set GITSI_E2E_DEVSTACK_DOCKER=1 to run the disposable Docker lab")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	e := fixture(t)
	project := fmt.Sprintf("gitsi-worktree-lab-%x", time.Now().UnixNano())
	image := project + ":local"
	repo := t.TempDir()
	run := func(dir string, args ...string) string {
		t.Helper()
		out, err := Exec(ctx, dir, nil, nil, args...)
		if err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		return strings.TrimSpace(string(out))
	}
	write := func(dir, name, value string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(value), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	run(repo, "git", "init", "-q", "-b", "hub-edit")
	write(repo, "Dockerfile", "FROM busybox:1.37\nCOPY app.txt /app.txt\nCMD [\"sleep\", \"300\"]\n")
	write(repo, "app.txt", "committed\n")
	run(repo, "git", "add", ".")
	run(repo, "git", "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-qm", "initial")
	run(repo, "git", "remote", "add", "origin", "https://unreachable.invalid/app.git")
	t.Setenv("DEVSTACK_TEST_JAVA_OPTS", "-Xmx128m")
	write(e.Source, "compose.yml", "services:\n  api:\n    image: "+image+"\n    environment:\n      JAVA_OPTS: '${DEVSTACK_TEST_JAVA_OPTS}'\n    healthcheck:\n      test: [CMD-SHELL, 'test -s /app.txt']\n      interval: 200ms\n      retries: 2\n  helper:\n    image: busybox:1.37\n    command: [sleep, '300']\n")
	e.Manifest.Project = project
	e.Manifest.Mode = "hub"
	e.Bridge = filepath.Join(e.Work, "mirrors")
	e.Manifest.Compose = map[string]Group{"sample": {Name: project, Files: []string{"compose.yml"}}}
	e.Manifest.Components = map[string]Component{"api": {Group: "sample", Service: "api", Image: image, Repo: "app", Debug: "jvm", Build: &Build{
		Command: []string{"fixture-build"},
	}}, "helper": {Group: "sample", Service: "helper", Image: "busybox:1.37"}}
	e.Manifest.Repositories = map[string]Repository{"app": {Origin: "https://unreachable.invalid/app.git", Branch: "development"}}
	e.Worktrees = map[string]string{"app": repo}
	e.Run = func(ctx context.Context, dir string, env map[string]string, stdin io.Reader, args ...string) ([]byte, error) {
		if args[0] == "fixture-build" {
			return Exec(ctx, dir, nil, nil, "docker", "build", "--pull=false", "-t", image, env["GITSI_DEVSTACK_REPO"])
		}
		return Exec(ctx, dir, env, stdin, args...)
	}
	service := e.Manifest.Components["api"]
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_, _ = e.Stop(cleanup, nil)
		if _, err := e.compose(cleanup, service, "down", "--volumes"); err != nil {
			t.Error(err)
		}
		if _, err := Exec(cleanup, e.Source, nil, nil, "docker", "image", "rm", image); err != nil {
			t.Log(err)
		}
	})
	assertRunning := func(want string) {
		t.Helper()
		got, err := e.compose(ctx, service, "exec", "-T", "api", "cat", "/app.txt")
		if err != nil || strings.TrimSpace(string(got)) != want {
			t.Fatalf("running container returned %q, %v, want %q", got, err, want)
		}
	}
	apply := func(want string) {
		t.Helper()
		if _, err := e.Apply(ctx, []string{"api"}, false); err != nil {
			t.Fatal(err)
		}
		assertRunning(want)
	}
	containerID := func() string {
		t.Helper()
		out, err := e.compose(ctx, service, "ps", "-q", "api")
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(out))
	}
	write(repo, "app.txt", "working copy one\n")
	apply("working copy one")
	before := containerID()
	apply("working copy one")
	if containerID() != before {
		t.Fatal("applying the same worktree recreated the container")
	}
	write(repo, "app.txt", "working copy two\n")
	apply("working copy two")
	if containerID() == before {
		t.Fatal("applying updated source did not recreate the container")
	}
	if err := os.MkdirAll(e.Bridge, 0o700); err != nil {
		t.Fatal(err)
	}
	bridge := filepath.Join(e.Bridge, "app.git")
	run(e.Bridge, "git", "init", "--quiet", "--bare", bridge)
	origin := filepath.Join(t.TempDir(), "origin")
	run(e.Source, "git", "clone", "--quiet", repo, origin)
	publish := func(value string) {
		t.Helper()
		write(origin, "app.txt", value+"\n")
		run(origin, "git", "commit", "-qam", value)
		run(origin, "git", "push", "--quiet", bridge, "HEAD:refs/gitsi/mirror/development")
	}
	run(origin, "git", "config", "user.name", "Fixture")
	run(origin, "git", "config", "user.email", "fixture@example.invalid")
	publish("first mirror build")
	var output strings.Builder
	if _, err := e.refreshMirrors(ctx, "", &output); err != nil {
		t.Fatal(err)
	}
	publish("mirror ahead of local")
	if _, err := e.refreshMirrors(ctx, "", &output); err != nil {
		t.Fatal(err)
	}
	assertRunning("working copy two")
	if !strings.Contains(output.String(), "app/development reached ") {
		t.Fatalf("missing notice for held worktree: %s", output.String())
	}
	e.Worktrees = nil
	apply("mirror ahead of local")
	publish("mirror applied automatically")
	if _, err := e.refreshMirrors(ctx, "", &output); err != nil {
		t.Fatal(err)
	}
	assertRunning("mirror applied automatically")
	imageID := func() string { return run(e.Source, "docker", "inspect", "--format", "{{.Image}}", containerID()) }
	baseline := imageID()
	develop := func(action, want string) ServiceVersion {
		t.Helper()
		state, err := e.Develop(ctx, Development{Action: action, Service: "api", Repository: "app", Worktree: repo})
		if err != nil {
			t.Fatal(err)
		}
		assertRunning(want)
		return state.Applied.Services["api"]
	}
	version := develop("debug", "working copy two")
	address := fmt.Sprintf("127.0.0.1:%d", version.DebugPort)
	if !version.Hold || version.DebugPort == 0 || !slices.Contains(strings.Fields(run(e.Source, "docker", "port", containerID(), "5005/tcp")), address) {
		t.Fatalf("debug should hold the working copy and use %s: %+v", address, version)
	}
	if opts := run(e.Source, "docker", "exec", containerID(), "printenv", "JAVA_OPTS"); opts != "-Xmx128m "+jdwpOption {
		t.Fatalf("debug JAVA_OPTS = %q", opts)
	}
	debugContainer := containerID()
	publish("merge during debugging")
	output.Reset()
	if _, err := e.refreshMirrors(ctx, "", &output); err != nil {
		t.Fatal(err)
	}
	assertRunning("working copy two")
	if !strings.Contains(output.String(), "app/development reached ") {
		t.Fatalf("missing notice for debugging service: %s", output.String())
	}
	if _, err := e.compose(ctx, service, "up", "-d", "--no-deps", "helper"); err != nil {
		t.Fatal(err)
	}
	beforeConflict, err := e.Status()
	if err != nil {
		t.Fatal(err)
	}
	conflict, err := e.Preview(ctx, []string{"helper"}, beforeConflict)
	if err != nil || !slices.ContainsFunc(conflict.Errors, func(problem string) bool {
		return strings.Contains(problem, "outside this devstack workspace")
	}) {
		t.Fatalf("plan did not report the unmanaged helper: %v (%v)", conflict.Errors, err)
	}
	if _, err := e.Apply(ctx, []string{"helper"}, false); err == nil || !strings.Contains(err.Error(), "outside this devstack workspace") {
		t.Fatalf("up adopted a pre-existing helper with no rollback state: %v", err)
	}
	if raw, err := e.compose(ctx, service, "ps", "-q", "helper"); err != nil || len(strings.TrimSpace(string(raw))) == 0 {
		t.Fatalf("the rejected apply stopped the pre-existing helper: %v", err)
	}
	if _, err := e.compose(ctx, service, "rm", "-sf", "helper"); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DEVSTACK_TEST_JAVA_OPTS", "-Xmx256m")
	expanded, err := e.Apply(ctx, []string{"helper"}, false)
	if err != nil {
		t.Fatal(err)
	}
	if held := expanded.Applied.Services["api"]; !held.Hold || held.DebugPort != version.DebugPort {
		t.Fatalf("up discarded the debug session while adding another service: %+v", held)
	}
	if containerID() != debugContainer {
		t.Fatal("up recreated the debug container")
	}
	if opts := run(e.Source, "docker", "exec", containerID(), "printenv", "JAVA_OPTS"); opts != "-Xmx128m "+jdwpOption {
		t.Fatalf("up changed the held JVM settings: %q", opts)
	}
	assertRunning("working copy two")
	if raw, err := e.compose(ctx, service, "ps", "-q", "helper"); err != nil || len(strings.TrimSpace(string(raw))) == 0 {
		t.Fatalf("up did not start the newly selected helper: %v", err)
	}
	preview, err := e.Preview(ctx, []string{"helper"}, expanded)
	if err != nil {
		t.Fatal(err)
	}
	if preview.Services["api"].DebugPort != version.DebugPort || !slices.ContainsFunc(preview.Components, func(item Planned) bool {
		return item.Name == "api" && item.Action == "keep deployed image"
	}) {
		t.Fatalf("plan did not report that the debugger will stay active: %+v", preview)
	}
	version = develop("undo", "mirror applied automatically")
	if actual := imageID(); actual != baseline {
		t.Fatalf("undo image ID = %s, want %s", actual, baseline)
	}
	if opts := run(e.Source, "docker", "exec", containerID(), "printenv", "JAVA_OPTS"); opts != "-Xmx128m" || version.DebugPort != 0 || !version.Hold {
		t.Fatalf("undo configuration: JAVA_OPTS = %q, version = %+v", opts, version)
	}
	if ports := run(e.Source, "docker", "port", containerID()); strings.Contains(ports, "5005/tcp") {
		t.Fatalf("undo left the debugger published: %s", ports)
	}
	restoredContainer := containerID()
	apply("mirror applied automatically")
	if opts := run(e.Source, "docker", "exec", containerID(), "printenv", "JAVA_OPTS"); opts != "-Xmx128m" || containerID() != restoredContainer || imageID() != baseline {
		t.Fatalf("up changed the restored deployment: JAVA_OPTS = %q", opts)
	}
	t.Setenv("DEVSTACK_TEST_JAVA_OPTS", "-Xmx512m")
	version = develop("follow", "merge during debugging")
	if version.Hold || version.DebugPort != 0 || version.Branch != "development" {
		t.Fatalf("follow should release the service to development: %+v", version)
	}
	if opts := run(e.Source, "docker", "exec", containerID(), "printenv", "JAVA_OPTS"); opts != "-Xmx256m" {
		t.Fatalf("follow did not use the settings from the last up: %q", opts)
	}
	publish("merge after follow")
	if _, err := e.refreshMirrors(ctx, "", &output); err != nil {
		t.Fatal(err)
	}
	assertRunning("merge after follow")
}

const composeFixture = `services:
  proxy:
    image: nginx:1.27-alpine
    ports: ["127.0.0.1::18080"]
    volumes:
      - ./nginx.conf:/etc/nginx/nginx.conf:ro
      - ${GITSI_DEVSTACK_ROUTES:-./routes}:/routes:ro
  upstream:
    image: nginx:1.27-alpine
    volumes:
      - ./upstream.conf:/etc/nginx/conf.d/default.conf:ro
  consumer:
    image: busybox:1.37
    command: [sh, -c, 'test -s /data/marker || printf "%s" "$PROFILE" > /data/marker; exec sleep 86400']
    environment:
      PROFILE: ${PROFILE:-unset}
    volumes: [data:/data]
    healthcheck:
      test: [CMD-SHELL, 'test "$PROFILE" != broken']
      interval: 200ms
      retries: 1
  bad-build:
    image: busybox:1.37
volumes:
  data:
`
const nginxFixture = `worker_processes 1;
events {}
stream {
    resolver 127.0.0.11;
    include /routes/routes.conf;
}
`
const upstreamFixture = `server { listen 18081; location / { return 200 "local"; } }
server { listen 18082; location / { return 200 "blue"; } }
server { listen 18083; location / { return 200 "green"; } }
`
