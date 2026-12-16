package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/app"
	"github.com/ShizukaJiku/gitsi/internal/devstack"
	"github.com/ShizukaJiku/gitsi/internal/dockercli"
	"github.com/ShizukaJiku/gitsi/internal/install"
	"github.com/ShizukaJiku/gitsi/internal/procx"
)

func TestDevstackMirrorThroughRealOpenSSH(t *testing.T) {
	hubHome, key := os.Getenv("GITSI_E2E_SSH_HUBHOME"), os.Getenv("GITSI_E2E_SSH_KEY")
	if hubHome == "" || key == "" {
		t.Skip("requires the disposable OpenSSH server from scripts/e2e-ssh.ps1")
	}
	port, err := strconv.Atoi(os.Getenv("GITSI_E2E_SSH_PORT"))
	if err != nil {
		t.Fatal(err)
	}
	docker, err := exec.LookPath("docker")
	if err != nil {
		t.Skip("requires Docker")
	}
	// the build pulls a Linux image: Docker in Windows-containers mode (a CI runner's) cannot
	if out, err := procx.Background(exec.Command(docker, "--context", "default", "info", "--format", "{{.OSType}}")).Output(); err != nil || strings.TrimSpace(string(out)) != "linux" {
		t.Skip("requires Docker with Linux containers")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	dir := t.TempDir()
	project := fmt.Sprintf("devstack-mirror-%x", time.Now().UnixNano())
	image := project + ":local"
	write := func(path string, data []byte) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	run := func(cmd *exec.Cmd) string {
		t.Helper()
		out, err := procx.Background(cmd).CombinedOutput()
		if err != nil {
			t.Fatalf("%v: %v\n%s", cmd.Args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	hubRoot := filepath.Join(dir, "hub")
	hubBinary := filepath.Join(hubRoot, "gitsi.exe")
	hubConfig := filepath.Join(hubHome, ".gitsi", "config.json")
	previousHubConfig, err := os.ReadFile(hubConfig)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	hubSettings, err := json.Marshal(map[string]any{"version": 1, "role": "hub", "home": hubRoot})
	if err != nil {
		t.Fatal(err)
	}
	write(hubConfig, hubSettings)
	t.Cleanup(func() {
		if previousHubConfig == nil {
			if err := os.Remove(hubConfig); err != nil && !errors.Is(err, os.ErrNotExist) {
				t.Error(err)
			}
		} else if err := os.WriteFile(hubConfig, previousHubConfig, 0o600); err != nil {
			t.Error(err)
		}
	})
	buildGitsi(t, hubBinary)
	if _, err := dockercli.Publish(hubRoot, io.Discard); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(hubRoot, dockercli.Dir, "cli-plugins", "docker-compose.exe")); err != nil {
		t.Fatalf("the hub needs a Docker Compose plugin: %v", err)
	}
	hubPath := os.Getenv("PATH")
	hub := func(args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(ctx, hubBinary, append([]string{"--json", "devstack"}, args...)...)
		cmd.Env = append(os.Environ(), "USERPROFILE="+hubHome, "HOME="+hubHome, "PATH="+hubPath)
		var diagnostic bytes.Buffer // progress goes to stderr: only stdout is the JSON
		cmd.Stderr = &diagnostic
		out, err := procx.Background(cmd).Output()
		if err != nil {
			t.Fatalf("hub %v: %v\n%s%s", args, err, out, diagnostic.String())
		}
		return strings.TrimSpace(string(out))
	}
	edgeHome := filepath.Join(dir, "edge")
	cfg, err := json.Marshal(map[string]any{
		"version": 1, "role": "edge",
		"hub":    map[string]any{"host": "127.0.0.1", "user": os.Getenv("USERNAME"), "port": port, "key_file": key},
		"policy": map[string]any{"allow_send": true, "allow_exec": true},
	})
	if err != nil {
		t.Fatal(err)
	}
	write(filepath.Join(edgeHome, ".gitsi", "config.json"), cfg)
	t.Setenv("USERPROFILE", edgeHome)
	t.Setenv("HOME", edgeHome)
	cache := filepath.Join(edgeHome, "cache")
	t.Setenv("LOCALAPPDATA", cache)
	t.Setenv("DOCKER_CONFIG", filepath.Join(edgeHome, ".docker"))
	var edgePath []string
	for _, entry := range filepath.SplitList(hubPath) {
		if _, err := os.Stat(filepath.Join(entry, "docker.exe")); os.IsNotExist(err) {
			edgePath = append(edgePath, entry)
		}
	}
	t.Setenv("PATH", strings.Join(edgePath, string(os.PathListSeparator)))
	if local, err := exec.LookPath("docker"); err == nil {
		t.Fatalf("edge fixture can still find the local Docker installation: %s", local)
	}
	edge := func(args ...string) string {
		t.Helper()
		var out, diagnostic bytes.Buffer
		if code := app.Run(ctx, append([]string{"--json"}, args...), strings.NewReader(""), &out, &diagnostic); code != 0 {
			t.Fatalf("edge %v: code %d\n%s%s", args, code, out.String(), diagnostic.String())
		}
		return out.String()
	}
	if code := app.Run(ctx, []string{"config", "set", "hub.host", "127.0.0.1"}, strings.NewReader(""), io.Discard, os.Stderr); code != 0 {
		t.Fatalf("config set: code %d", code)
	}
	gitBin, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	git := func(args ...string) string {
		t.Helper()
		return run(exec.CommandContext(ctx, gitBin, args...))
	}
	origins := filepath.Join(dir, "origins")
	originRepo := filepath.Join(origins, "app.git")
	git("init", "-q", "--bare", originRepo)
	checkout := filepath.Join(dir, "checkout")
	git("init", "-q", "-b", "main", checkout)
	git("-C", checkout, "config", "user.name", "Fixture")
	git("-C", checkout, "config", "user.email", "fixture@example.invalid")
	commit := func(branch, content string) string {
		t.Helper()
		write(filepath.Join(checkout, "index.html"), []byte(content))
		git("-C", checkout, "add", "index.html")
		git("-C", checkout, "commit", "-qm", content)
		git("-C", checkout, "push", "-q", originRepo, "HEAD:refs/heads/"+branch)
		return git("-C", checkout, "rev-parse", "HEAD")
	}
	first := commit("main", "first Orders revision")
	git("-C", checkout, "switch", "-qc", "unrelated")
	unrelated := commit("unrelated", "unrelated work")
	git("-C", checkout, "switch", "-q", "main")
	origin := httptest.NewTLSServer(&cgi.Handler{
		Path: gitBin, Args: []string{"http-backend"},
		Env: []string{"GIT_PROJECT_ROOT=" + filepath.ToSlash(origins), "GIT_HTTP_EXPORT_ALL=1"},
	})
	t.Cleanup(origin.Close)
	ca := filepath.Join(dir, "origin-ca.pem")
	write(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: origin.Certificate().Raw}))
	gitConfig := filepath.Join(edgeHome, ".gitconfig")
	write(gitConfig, []byte("[http]\n\tsslBackend = openssl\n"))
	t.Setenv("GIT_CONFIG_GLOBAL", gitConfig)
	t.Setenv("GIT_SSL_CAINFO", ca)

	source := filepath.Join(dir, "project")
	file := filepath.Join(source, "devstack.yml")
	write(file, []byte(fmt.Sprintf(`x-devstack:
  version: 1
  project: %s
  mode: hub
  files: [Dockerfile]
  compose:
    fixture: {name: %s, files: [compose.yml]}
  repositories:
    app: {origin: %s/app.git, branch: main}
  components:
    api:
      group: fixture
      service: api
      repo: app
      image: %s
      build: {docker: {dockerfile: Dockerfile}}
  selections: {orders: [api]}
  environments: {local: {}}
`, project, project, origin.URL, image)))
	composeFile := filepath.Join(source, "compose.yml")
	write(composeFile, []byte(fmt.Sprintf(`services:
  api:
    image: %s
    ports: ['127.0.0.1::8080']
    volumes: ['state:/state']
    healthcheck:
      test: [CMD, wget, -qO, /dev/null, 'http://127.0.0.1:8080/']
      interval: 250ms
      retries: 4
volumes: {state: {}}
`, image)))
	write(filepath.Join(source, "Dockerfile"), []byte(`FROM busybox:1.37
COPY index.html /www/index.html
CMD ["httpd", "-f", "-p", "8080", "-h", "/www"]
`))
	compose := func(ctx context.Context, args ...string) *exec.Cmd {
		return exec.CommandContext(ctx, docker, append([]string{"--context", "default", "compose", "-p", project, "-f", composeFile}, args...)...)
	}
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if out, err := procx.Background(compose(cleanup, "down", "--volumes")).CombinedOutput(); err != nil {
			t.Errorf("clean up Compose fixture: %v\n%s", err, out)
		}
		_ = procx.Background(exec.CommandContext(cleanup, docker, "--context", "default", "image", "rm", image)).Run()
	})
	hub("register", "--manifest", file)
	selection := []string{"--project", project, "--env", "local", "--service", "orders"}
	edge(append([]string{"devstack", "config", "list"}, selection...)...)
	var plan devstack.Plan
	planned := edge(append([]string{"devstack", "plan"}, selection...)...)
	if err := json.Unmarshal([]byte(planned), &plan); err != nil || len(plan.Errors) != 0 || plan.Revisions["app"] != first {
		t.Fatalf("plan from a clean edge did not resolve the selected branch: %v\n%s", err, planned)
	}
	clientDir := filepath.Join(cache, "gitsi", "docker", dockercli.Dir)
	for _, name := range []string{"docker.exe", "cli-plugins/docker-compose.exe"} {
		want, err := install.FileSHA256(filepath.Join(hubRoot, dockercli.Dir, filepath.FromSlash(name)))
		if err != nil {
			t.Fatal(err)
		}
		local := dockercli.LocalPath(clientDir, filepath.Join(edgeHome, ".docker"), dockercli.File{Rel: name})
		got, err := install.FileSHA256(local)
		if err != nil || got != want {
			t.Fatalf("edge %s has SHA-256 %q, expected %q: %v", name, got, want, err)
		}
	}
	if current := run(exec.CommandContext(ctx, filepath.Join(clientDir, "docker.exe"), "context", "show")); current != "default" {
		t.Fatalf("devstack changed the edge's active Docker context to %q", current)
	}
	t.Log("The edge read project settings and verified the downloaded Docker client without changing its active context")
	assertApplied := func(raw, want string) {
		t.Helper()
		var s devstack.State
		if err := json.Unmarshal([]byte(raw), &s); err != nil || s.Applied == nil || s.Applied.Revisions["app"] != want {
			t.Fatalf("deployment does not record %s: %v\n%s", want, err, raw)
		}
	}
	assertQuery := func(want string) {
		t.Helper()
		endpoint := run(compose(ctx, "port", "api", "8080"))
		client := &http.Client{Timeout: 5 * time.Second}
		resp, err := client.Get("http://" + endpoint)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err != nil || resp.StatusCode != http.StatusOK || string(body) != want {
			t.Fatalf("query returned %d %q (%v), want %q", resp.StatusCode, body, err, want)
		}
	}
	assertApplied(edge(append([]string{"devstack", "up"}, selection...)...), first)
	assertQuery("first Orders revision")
	bridge := filepath.Join(hubRoot, "repos", "app.git")
	if refs := git("-C", bridge, "for-each-ref", "--format=%(refname)"); refs != "refs/gitsi/mirror/main" {
		t.Fatalf("hub refs = %q, want only the selected mirror", refs)
	}
	if err := procx.Background(exec.CommandContext(ctx, gitBin, "-C", bridge, "cat-file", "-e", unrelated+"^{commit}")).Run(); err == nil {
		t.Fatal("commit on the unselected branch reached the hub")
	}
	t.Logf("The edge synced main at %s and the hub served it", first)
	container := run(compose(ctx, "ps", "-q", "api"))
	run(compose(ctx, "exec", "-T", "api", "sh", "-c", "echo fixture-data > /state/marker"))
	assertApplied(edge(append([]string{"devstack", "up"}, selection...)...), first)
	if got := run(compose(ctx, "ps", "-q", "api")); got != container {
		t.Fatal("repeating up recreated the clean deployment")
	}
	t.Log("Repeated up reused the healthy container")
	second := commit("main", "second Orders revision")
	edge("mirror", "sync", "app")
	if sha := git("-C", bridge, "rev-parse", "refs/gitsi/mirror/main"); sha != second {
		t.Fatalf("edge synced %s, want %s", sha, second)
	}
	origin.Close()
	assertApplied(hub(append([]string{"up"}, selection...)...), first) // the deployment keeps its commit until it is asked
	assertApplied(hub(append([]string{"up", "-update"}, selection...)...), second)
	assertQuery("second Orders revision")
	if got := run(compose(ctx, "exec", "-T", "api", "cat", "/state/marker")); got != "fixture-data" {
		t.Fatalf("the offline hub build lost the volume marker: %q", got)
	}
	t.Logf("With the HTTPS origin stopped, the hub built %s and preserved the named volume", second)
}
