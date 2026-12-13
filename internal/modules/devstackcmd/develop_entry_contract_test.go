package devstackcmd

import (
	"context"
	"errors"
	"runtime"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/module"
)

func TestDevelopRejectsMalformedHubSelectionsBeforeLoadingState(t *testing.T) {
	for name, args := range map[string][]string{
		"unexpected positional argument": {"api"},
		"invalid project name":           {"--project", "shop/prod"},
	} {
		t.Run(name, func(t *testing.T) {
			err := develop(t.Context(), &module.Env{Config: &config.Config{Role: config.RoleHub}}, "start", args)
			if err == nil || !strings.Contains(err.Error(), "usage: gitsi devstack start") {
				t.Fatalf("develop malformed selection error = %v", err)
			}
		})
	}
}

func TestDevelopKeepsHubOnlyTestActionOffTheEdge(t *testing.T) {
	err := develop(t.Context(), &module.Env{Config: &config.Config{Role: config.RoleEdge}}, "test", nil)
	if err == nil || !strings.Contains(err.Error(), "runs on the hub") {
		t.Fatalf("edge devstack test error = %v", err)
	}
}

func TestStartHubWithCanceledContextDoesNotLaunchOnWindows(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("the Unix implementation intentionally detaches the gateway process")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	err := startHub(ctx)
	if err == nil || errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("startHub canceled result = %v, want cancellation/start failure", err)
	}
}
