package devstackcmd

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/devstack"
	"github.com/ShizukaJiku/gitsi/internal/hubop"
)

func TestDistributedStopReturnsHubError(t *testing.T) {
	h := &hubFake{ops: map[string]hubop.Handler{
		"devstack.stop": func(_ context.Context, _ json.RawMessage, _ func(hubop.Event)) (any, error) {
			return nil, errors.New("hub refused stop")
		},
	}}
	env, stdout, _ := edgeEnv(h)
	env.Quiet = true
	err := (mod{}).distributed(t.Context(), env, "stop", "", "",
		devstack.Engine{Env: "dev", Manifest: devstack.Manifest{Project: "shop"}}, nil, true, fixMode{}, updateMode{}, false, false, false)
	if err == nil || !strings.Contains(err.Error(), "hub refused stop") {
		t.Fatalf("distributed stop with hub error = %v", err)
	}
	if stdout.Len() != 0 {
		t.Fatalf("distributed stop printed a state after hub error: %q", stdout.String())
	}
}
