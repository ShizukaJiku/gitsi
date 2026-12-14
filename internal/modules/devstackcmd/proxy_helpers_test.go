package devstackcmd

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/module"
)

func TestProxyCommandsWithoutBuildDestinations(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("GITSI_GATEWAY_DIR", dir)
	var stdout, stderr bytes.Buffer
	env := &module.Env{Stdout: &stdout, Stderr: &stderr, Config: config.Default()}
	if url, stop, err := buildProxy(t.Context(), env, false, nil); err != nil || url != "" {
		t.Fatalf("empty build proxy = %q, %v", url, err)
	} else {
		stop()
	}
	if url, err := hubProxy(""); err != nil || url != "" {
		t.Fatalf("no hub proxy = %q, %v", url, err)
	}
	if err := proxies(context.Background(), env, nil); err != nil || !strings.Contains(stdout.String(), "No edge keeps a build proxy open") {
		t.Fatalf("empty proxies output = %q, %v", stdout.String(), err)
	}
	if err := proxies(context.Background(), env, []string{"unexpected"}); err == nil || !strings.Contains(err.Error(), "usage") {
		t.Fatalf("proxy positional arg = %v", err)
	}
	if err := proxy(t.Context(), env, nil); err == nil || !strings.Contains(err.Error(), "offers no build destinations") {
		t.Fatalf("proxy without build targets = %v", err)
	}
	if err := proxy(t.Context(), env, []string{"unexpected"}); err == nil || !strings.Contains(err.Error(), "usage") {
		t.Fatalf("proxy positional arg = %v", err)
	}
}

func TestProxyRejectsNonLoopbackControlAddress(t *testing.T) {
	t.Setenv("GITSI_GATEWAY_CONTROL", "0.0.0.0:9182")
	if _, err := hubProxy(""); err == nil || !strings.Contains(err.Error(), "loopback") {
		t.Fatalf("non-loopback proxy control = %v", err)
	}
}
