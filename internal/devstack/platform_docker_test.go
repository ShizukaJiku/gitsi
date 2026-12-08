package devstack

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDockerPreparesPrivateGateway(t *testing.T) {
	if os.Getenv("GITSI_E2E_DEVSTACK_DOCKER") != "1" {
		t.Skip("set GITSI_E2E_DEVSTACK_DOCKER=1 to run the disposable Docker lab")
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	e := fixture(t)
	e.Run = Exec
	project := fmt.Sprintf("gitsi-platform-lab-%x", time.Now().UnixNano())
	file := "gateway.compose.yml"
	gateway := project + "-gateway"
	private := DockerNetwork{Name: project + "-private", Internal: true}
	compose := fmt.Sprintf(`services:
  relay:
    image: ${LAB_IMAGE}
    container_name: %s
    command: [sleep, "180"]
    networks: [private, default]
    volumes: [state:/state]
  proxy:
    image: busybox:1.37
    command: [sleep, "180"]
networks:
  private:
    name: %s
    external: true
volumes:
  state:
`, gateway, private.Name)
	if err := os.WriteFile(filepath.Join(e.Source, file), []byte(compose), 0o600); err != nil {
		t.Fatal(err)
	}
	e.Manifest.Compose = map[string]Group{"test": {Name: project, Files: []string{file}}}
	e.Manifest.Components["proxy"] = Component{Group: "test", Service: "proxy", Kind: "infra"}
	e.Manifest.Routing = &Routing{
		Proxy: "proxy", Gateway: gateway, ConnectNetwork: private.Name,
		GatewayCompose: &GatewayCompose{File: file, Project: project, Service: "relay", ImageVar: "LAB_IMAGE", Image: "busybox:1.37", Network: private},
	}
	t.Setenv("LAB_IMAGE", "busybox:1.37")
	proxy := Component{Group: "test", Service: "proxy"}
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if _, err := e.compose(cleanup, proxy, "down", "--volumes"); err != nil {
			t.Error(err)
		}
		_, _ = Exec(cleanup, e.Source, nil, nil, "docker", "network", "rm", private.Name)
	})
	if err := e.EnsureGateway(ctx); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) string {
		t.Helper()
		out, err := Exec(ctx, e.Source, nil, nil, append([]string{"docker"}, args...)...)
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(out))
	}
	id := run("container", "inspect", "--format", "{{.Id}}", gateway)
	run("exec", gateway, "touch", "/state/checkpoint")
	run("container", "stop", "-t", "0", gateway)
	if err := e.EnsureGateway(ctx); err != nil {
		t.Fatal(err)
	}
	if got := run("container", "inspect", "--format", "{{.Id}}", gateway); got != id {
		t.Fatalf("gateway was replaced, got %s want %s", got, id)
	}
	run("exec", gateway, "test", "-f", "/state/checkpoint")
	wrong := private
	wrong.Internal = false
	if err := e.ensureNetwork(ctx, wrong); err == nil {
		t.Fatal("incompatible existing network was accepted")
	}
	if _, err := e.compose(ctx, proxy, "up", "-d", proxy.Service); err != nil {
		t.Fatal(err)
	}
	plan := Plan{Components: []Planned{{Kind: "remote"}}}
	for range 2 {
		if err := e.connectRoutes(ctx, plan); err != nil {
			t.Fatal(err)
		}
	}
	peers := run("network", "inspect", "--format", "{{len .Containers}}", private.Name)
	if peers != "2" {
		t.Fatalf("private network has %s attached containers, want 2", peers)
	}
}
