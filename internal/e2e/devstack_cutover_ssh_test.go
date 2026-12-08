package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/app"
	"github.com/ShizukaJiku/gitsi/internal/devstack"
	"github.com/ShizukaJiku/gitsi/internal/gateway"
	"github.com/ShizukaJiku/gitsi/internal/procx"
)

func TestDevstackCutoverThroughRealOpenSSH(t *testing.T) {
	home, key := os.Getenv("GITSI_E2E_SSH_HUBHOME"), os.Getenv("GITSI_E2E_SSH_KEY")
	image := os.Getenv("GITSI_E2E_GATEWAY_IMAGE")
	if home == "" || key == "" || image == "" {
		t.Skip("requires the disposable OpenSSH server and GITSI_E2E_GATEWAY_IMAGE")
	}
	sshPort, err := strconv.Atoi(os.Getenv("GITSI_E2E_SSH_PORT"))
	if err != nil {
		t.Fatal(err)
	}
	_, controlPort, err := net.SplitHostPort(os.Getenv("GITSI_E2E_GATEWAY_CONTROL"))
	if err != nil {
		t.Fatal(err)
	}
	grace := gateway.IdleGrace
	gateway.IdleGrace = 2 * time.Second // the supervisor ends once its targets are idle
	t.Cleanup(func() { gateway.IdleGrace = grace })
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Minute)
	defer cancel()
	dir := t.TempDir()
	project := fmt.Sprintf("devstack-cutover-%x", time.Now().UnixNano())
	relayProject, relay, network := project+"-relay", project+"-gateway", project+"-private"
	failingBuilder := project + "-fail-build"
	docker := func(ctx context.Context, args ...string) (string, error) {
		cmd := procx.Background(exec.CommandContext(ctx, "docker", append([]string{"--context", "default"}, args...)...))
		out, err := cmd.CombinedOutput()
		return strings.TrimSpace(string(out)), err
	}
	requireDocker := func(args ...string) string {
		t.Helper()
		out, err := docker(ctx, args...)
		if err != nil {
			t.Fatalf("docker %v: %v\n%s", args, err, out)
		}
		return out
	}
	write := func(file, content string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	requireDocker("image", "inspect", "--format", "{{.Id}}", image)
	requireDocker("network", "create", "--internal", network)
	relayFile, composeFile := filepath.Join(dir, "relay.yml"), filepath.Join(dir, "compose.yml")
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if _, err := docker(cleanup, "container", "inspect", failingBuilder); err == nil {
			if out, err := docker(cleanup, "container", "rm", "--force", failingBuilder); err != nil {
				t.Errorf("remove fixture builder: %v\n%s", err, out)
			}
		}
		for _, fixture := range []struct{ name, file string }{{project, composeFile}, {relayProject, relayFile}} {
			if _, err := os.Stat(fixture.file); err == nil {
				if out, err := docker(cleanup, "compose", "-p", fixture.name, "-f", fixture.file, "down", "--volumes"); err != nil {
					t.Errorf("stop fixture %s: %v\n%s", fixture.name, err, out)
				}
			}
		}
		if out, err := docker(cleanup, "network", "rm", network); err != nil {
			t.Errorf("remove fixture network %s: %v\n%s", network, err, out)
		}
	})
	subnet, err := netip.ParsePrefix(requireDocker("network", "inspect", "--format", "{{(index .IPAM.Config 0).Subnet}}", network))
	if err != nil {
		t.Fatal(err)
	}
	bind := subnet.Masked().Addr().Next().Next()
	write(relayFile, fmt.Sprintf(`services:
  gateway:
    image: %q
    container_name: %s
    ports: ['127.0.0.1:%s:9182']
    environment:
      GITSI_GATEWAY_NETWORKS: '{"integration":{"bind":"%s","source":"%s"}}'
    networks:
      default: {}
      private: {ipv4_address: %s}
networks:
  private: {external: true, name: %s}
`, image, relay, controlPort, bind, subnet, bind, network))
	requireDocker("compose", "-p", relayProject, "-f", relayFile, "up", "-d", "--no-build")

	blue := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "blue") }))
	green := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "green") }))
	t.Cleanup(blue.Close)
	t.Cleanup(green.Close)
	write(filepath.Join(home, ".gitsi", "config.json"), `{"version":1,"role":"hub"}`)
	hubBinary := filepath.Join(home, ".gitsi", "gitsi.exe")
	buildGitsi(t, hubBinary)
	edgeHome := filepath.Join(dir, "edge")
	write(filepath.Join(edgeHome, ".gitsi", "config.json"), fmt.Sprintf(`{
  "version":1,"role":"edge",
  "hub":{"host":"127.0.0.1","user":%q,"port":%d,"key_file":%q},
  "policy":{"allow_send":true,"allow_exec":true,"allow_gateway":true}
}`, os.Getenv("USERNAME"), sshPort, key))
	t.Setenv("USERPROFILE", edgeHome)
	t.Setenv("HOME", edgeHome)
	t.Setenv("GITSI_GATEWAY_DIR", filepath.Join(edgeHome, ".gitsi", "gateway"))
	t.Setenv("LAB_BLUE", strings.TrimPrefix(blue.URL, "http://"))
	t.Setenv("LAB_GREEN", strings.TrimPrefix(green.URL, "http://"))

	manifest := filepath.Join(dir, "devstack.yml")
	write(manifest, fmt.Sprintf(cutoverManifest, project, project, failingBuilder, relay, network, relay))
	write(composeFile, cutoverCompose)
	write(filepath.Join(dir, "nginx.conf"), "worker_processes 1;\nevents {}\nstream { resolver 127.0.0.11; include /routes/routes.conf; }\n")
	write(filepath.Join(dir, "upstream.conf"), `server { listen 18081; location / { return 200 "local"; } }`)
	register := procx.Background(exec.CommandContext(ctx, hubBinary, "devstack", "register", "--manifest", manifest))
	register.Env = append(os.Environ(), "USERPROFILE="+home, "HOME="+home)
	if out, err := register.CombinedOutput(); err != nil {
		t.Fatalf("register: %v\n%s", err, out)
	}
	command := func(ctx context.Context, verb, profile string, output, diagnostics io.Writer, services ...string) int {
		args := []string{"--json", "devstack", verb, "--project", project, "--env", profile}
		for _, service := range services {
			args = append(args, "--service", service)
		}
		return app.Run(ctx, args, strings.NewReader(""), output, diagnostics)
	}
	start := func(ctx context.Context, profile string, services ...string) (<-chan int, *lockedBuf, *lockedBuf) {
		out, diagnostic := &lockedBuf{}, &lockedBuf{}
		done := make(chan int, 1)
		go func() { done <- command(ctx, "up", profile, out, diagnostic, services...) }()
		return done, out, diagnostic
	}
	assertResponse := func(want string, endpoint string, candidate *lockedBuf) {
		t.Helper()
		client := &http.Client{Timeout: 2 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
		var last string
		for until := time.Now().Add(45 * time.Second); time.Now().Before(until); {
			res, err := client.Get("http://" + endpoint)
			if err == nil {
				body, err := io.ReadAll(res.Body)
				res.Body.Close()
				last = fmt.Sprintf("HTTP %d %q (%v)", res.StatusCode, body, err)
				if err == nil && res.StatusCode == 200 && string(body) == want {
					return
				}
			} else {
				last = err.Error()
			}
			time.Sleep(100 * time.Millisecond)
		}
		diagnostics := ""
		if candidate != nil {
			diagnostics = candidate.String()
		}
		t.Fatalf("proxy at %s did not serve %q (last response: %s)\n%s", endpoint, want, last, diagnostics)
	}
	blueCtx, stopBlue := context.WithCancel(ctx)
	defer stopBlue()
	blueDone, out, diag := start(blueCtx, "blue", "consumer")
	for until := time.Now().Add(time.Minute); !strings.Contains(out.String(), `"applied"`); {
		select {
		case code := <-blueDone:
			t.Fatalf("initial edge up ended (%d): %s%s", code, out, diag)
		case <-time.After(150 * time.Millisecond):
			if time.Now().After(until) {
				t.Fatalf("initial edge up did not apply: %s%s", out, diag)
			}
		}
	}
	compose := []string{"compose", "-p", project, "-f", composeFile}
	endpoint := requireDocker(append(compose, "port", "proxy", "18080")...)
	assertResponse("blue", endpoint, nil)
	assertRestored := func(done <-chan int, diag *lockedBuf, stage string) {
		t.Helper()
		select {
		case code := <-done:
			if code == 0 {
				t.Fatalf("%s unexpectedly succeeded", stage)
			}
		case <-ctx.Done():
			t.Fatalf("%s did not finish: %s", stage, diag)
		}
		var output, diagnostics bytes.Buffer
		var status devstack.State
		code := command(ctx, "status", "blue", &output, &diagnostics)
		if err := json.Unmarshal(output.Bytes(), &status); code != 0 || err != nil || status.Applied == nil ||
			status.Applied.Environment != "blue" || status.Restoration != "restored" || status.Stage != stage {
			t.Fatalf("expected recovery after %s: %s %s\n%s", stage, &output, &diagnostics, diag)
		}
		assertResponse("blue", endpoint, diag)
		if profile := requireDocker(append(compose, "exec", "-T", "consumer", "printenv", "PROFILE")...); profile != "blue" {
			t.Fatalf("recovery after %s left the consumer in profile %q", stage, profile)
		}
	}
	failedBuild, _, diag := start(ctx, "broken", "consumer", "bad-build")
	for until := time.Now().Add(20 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		if running, err := docker(ctx, "container", "inspect", "--format", "{{.State.Running}}", failingBuilder); err == nil && running == "true" {
			break
		}
		if time.Now().After(until) {
			t.Fatalf("intentional build failure never started: %s", diag)
		}
	}
	assertResponse("blue", endpoint, diag)
	requireDocker("exec", failingBuilder, "touch", "/tmp/fail-build")
	assertRestored(failedBuild, diag, "build")
	failedHealth, _, diag := start(ctx, "broken", "consumer")
	assertResponse("green", endpoint, diag)
	// Make the healthcheck fail after we have seen the candidate serve real traffic.
	trigger := append(compose, "exec", "-T", "consumer", "sh", "-c", `test "$PROFILE" = broken && touch /tmp/fail-healthcheck`)
	for until := time.Now().Add(30 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		if _, err := docker(ctx, trigger...); err == nil {
			break
		}
		if time.Now().After(until) {
			t.Fatalf("consumer did not start with the candidate settings: %s", diag)
		}
	}
	assertRestored(failedHealth, diag, "services")
	var localOut, localDiag bytes.Buffer
	if code := command(ctx, "up", "local", &localOut, &localDiag, "consumer"); code != 0 {
		t.Fatalf("return to local (%d): %s%s", code, &localOut, &localDiag)
	}
	assertResponse("local", endpoint, nil)
	var gatewayStatus struct {
		Listeners map[string]json.RawMessage
	}
	statusJSON := requireDocker("exec", relay, "gitsi", "--json", "gateway", "status")
	if err := json.Unmarshal([]byte(statusJSON), &gatewayStatus); err != nil || gatewayStatus.Listeners == nil || len(gatewayStatus.Listeners) != 0 {
		t.Fatalf("returning to local left remote listeners: %v\n%s", err, statusJSON)
	}
	select {
	case code := <-blueDone:
		if code != 0 {
			t.Fatalf("supervised edge ended with code %d", code)
		}
	case <-ctx.Done():
		t.Fatal("edge did not exit after returning to local")
	}
	t.Log("Nginx kept serving blue during the failed build, restored blue after green failed healthchecks, and returned to local")
}

const cutoverManifest = `x-devstack:
  version: 1
  project: %s
  mode: hub
  files: [nginx.conf, upstream.conf]
  compose:
    stack: {name: %s, files: [compose.yml]}
  components:
    proxy: {kind: infra, group: stack, service: proxy, requires: [upstream]}
    upstream: {kind: infra, group: stack, service: upstream}
    consumer: {group: stack, service: consumer, requires: [proxy, backend]}
    backend: {kind: virtual}
    bad-build:
      group: stack
      service: bad-build
      image: busybox:1.37
      build: {command: [docker, run, --rm, --name, %s, busybox:1.37, sh, -c, 'until test -f /tmp/fail-build; do sleep 1; done; exit 1']}
  environments:
    blue:
      variables: {PROFILE: blue}
      targets:
        backend: {address_var: LAB_BLUE, network: integration, protocol: http, port: 18082}
    broken:
      variables: {PROFILE: broken}
      targets:
        backend: {address_var: LAB_GREEN, network: integration, protocol: http, port: 18083}
    local:
      variables: {PROFILE: local}
  routing:
    proxy: proxy
    gateway: %s
    connect_network: %s
    address: %s
    routes:
      backend: {listen: 18080, local: 'upstream:18081'}
`

const cutoverCompose = `services:
  proxy:
    image: nginx:1.27-alpine
    ports: ['127.0.0.1::18080']
    volumes:
      - ./nginx.conf:/etc/nginx/nginx.conf:ro
      - ${GITSI_DEVSTACK_ROUTES:-./routes}:/routes:ro
  upstream:
    image: nginx:1.27-alpine
    volumes: ['./upstream.conf:/etc/nginx/conf.d/default.conf:ro']
  consumer:
    image: busybox:1.37
    command: [sleep, '300']
    environment: {PROFILE: '${PROFILE:-unset}'}
    healthcheck:
      test: [CMD-SHELL, 'test "$$PROFILE" != broken || { until test -f /tmp/fail-healthcheck; do sleep 1; done; exit 1; }']
      interval: 500ms
      timeout: 90s
      retries: 1
  bad-build:
    image: busybox:1.37
`
