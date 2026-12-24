package devstackcmd

import (
	"context"
	"errors"
	"io"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/devstack"
	"github.com/ShizukaJiku/gitsi/internal/gateway"
	"github.com/ShizukaJiku/gitsi/internal/module"
)

func TestEdgeSelectionLockAndWaitFailures(t *testing.T) {
	t.Setenv("GITSI_GATEWAY_CONTROL", "0.0.0.0:9182")
	if _, err := edgeSelectionLock("shop"); err == nil {
		t.Fatal("selection lock accepted a non-loopback control address")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := waitEdgeSelectionLock(ctx, io.Discard, "shop"); err == nil {
		t.Fatal("wait returned a lock with invalid gateway options")
	}
}

func TestWaitEdgeSelectionLockRetriesAfterBusyLock(t *testing.T) {
	t.Setenv("GITSI_GATEWAY_DIR", t.TempDir())
	release, err := edgeSelectionLock("busy")
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		time.Sleep(20 * time.Millisecond)
		release()
	}()
	unlock, err := waitEdgeSelectionLock(t.Context(), io.Discard, "busy")
	if err != nil {
		t.Fatal(err)
	}
	unlock()
}

func TestWaitGatewayRetriesOnTimerAndSuperviseReturnsWatchError(t *testing.T) {
	attempts := 0
	err := waitGateway(t.Context(), nil, func(context.Context) error {
		attempts++
		if attempts == 1 {
			return errors.New("not ready yet")
		}
		return nil
	})
	if err != nil || attempts != 2 {
		t.Fatalf("wait result=%v attempts=%d", err, attempts)
	}
	watch := make(chan error, 1)
	watch <- errors.New("gateway stopped")
	if err := supervise(t.Context(), &module.Env{Quiet: true}, request{Project: "shop", Environment: "dev"}, edgeGateway{watch: watch}); err == nil || !strings.Contains(err.Error(), "gateway stopped") {
		t.Fatalf("supervise watch error = %v", err)
	}
}

func TestProviderHandlerRejectsUnavailableConfiguredCommand(t *testing.T) {
	name := filepath.Join(t.TempDir(), "missing-provider")
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	env := &module.Env{Config: config.Default()}
	env.Config.Providers = map[string][]string{"unavailable": {name}}
	if _, err := providerHandler(env, "unavailable"); err == nil || !strings.Contains(err.Error(), "not available on this edge") {
		t.Fatalf("unavailable provider error = %v", err)
	}
}

func TestHubGatewayReportsUnavailableProjectGateway(t *testing.T) {
	t.Setenv("GITSI_GATEWAY_DIR", t.TempDir())
	e := devstack.Engine{
		Manifest: devstack.Manifest{Routing: &devstack.Routing{Gateway: "gateway"}},
		Run: func(context.Context, string, map[string]string, io.Reader, ...string) ([]byte, error) {
			return nil, errors.New("container unavailable")
		},
	}
	if _, err := hubGateway(t.Context(), e, gateway.Command{Verb: "up"}); err == nil || !strings.Contains(err.Error(), "start project gateway") {
		t.Fatalf("hub gateway error = %v", err)
	}
}
