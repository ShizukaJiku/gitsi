package devstackcmd

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/devstack"
	"github.com/ShizukaJiku/gitsi/internal/gateway"
)

func TestHubGatewayStartsConfiguredProjectGateway(t *testing.T) {
	t.Setenv("GITSI_GATEWAY_CONTROL", "127.0.0.1:9182")

	t.Run("ready after startup", func(t *testing.T) {
		statusCalls := 0
		started := false
		e := devstack.Engine{
			Env:    "local",
			Source: t.TempDir(),
			Manifest: devstack.Manifest{Environments: map[string]devstack.Environment{"local": {}}, Routing: &devstack.Routing{
				Gateway:     "project-gateway",
				GatewayStep: &devstack.Step{Command: []string{"start-project-gateway"}},
			}},
			Run: func(_ context.Context, _ string, _ map[string]string, _ io.Reader, args ...string) ([]byte, error) {
				if len(args) > 0 && args[0] == "start-project-gateway" {
					started = true
					return nil, nil
				}
				if strings.Contains(strings.Join(args, " "), "gateway status") {
					statusCalls++
					if statusCalls == 1 {
						return nil, errors.New("gateway is not running")
					}
					return []byte(`{"status":"ready"}`), nil
				}
				return nil, errors.New("unexpected gateway command")
			},
		}
		got, err := hubGateway(t.Context(), e, gateway.Command{Verb: "up"})
		if err != nil || string(got) != `{"status":"ready"}` {
			t.Fatalf("hubGateway up = %s, %v", got, err)
		}
		if !started || statusCalls != 3 {
			t.Fatalf("startup=%v status calls=%d, want startup and preflight/wait/final status", started, statusCalls)
		}
	})

	t.Run("startup failure", func(t *testing.T) {
		want := errors.New("cannot start project gateway")
		statusCalls := 0
		e := devstack.Engine{
			Env:    "local",
			Source: t.TempDir(),
			Manifest: devstack.Manifest{Environments: map[string]devstack.Environment{"local": {}}, Routing: &devstack.Routing{
				Gateway:     "project-gateway",
				GatewayStep: &devstack.Step{Command: []string{"start-project-gateway"}},
			}},
			Run: func(_ context.Context, _ string, _ map[string]string, _ io.Reader, args ...string) ([]byte, error) {
				if strings.Contains(strings.Join(args, " "), "gateway status") {
					statusCalls++
					return nil, errors.New("gateway is not running")
				}
				return nil, want
			},
		}
		_, err := hubGateway(t.Context(), e, gateway.Command{Verb: "up"})
		if !errors.Is(err, want) || !strings.Contains(err.Error(), "start project gateway") {
			t.Fatalf("hubGateway startup failure = %v", err)
		}
		if statusCalls != 1 {
			t.Fatalf("status calls=%d, want only initial probe", statusCalls)
		}
	})
}
