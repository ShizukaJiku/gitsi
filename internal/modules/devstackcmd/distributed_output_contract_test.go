package devstackcmd

import (
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/devstack"
	"github.com/ShizukaJiku/gitsi/internal/hubop"
)

func TestDistributedStopReturnsStateOutputError(t *testing.T) {
	h := &hubFake{ops: map[string]hubop.Handler{
		"devstack.stop": answer(devstack.State{Stage: "idle"}),
	}}
	env, _, _ := edgeEnv(h)
	env.Quiet = true
	env.Stdout = rejectedWriter{}
	err := (mod{}).distributed(t.Context(), env, "stop", "", "",
		devstack.Engine{Env: "dev", Manifest: devstack.Manifest{Project: "shop"}}, nil, true, fixMode{}, updateMode{}, false, false, false)
	if err == nil || !strings.Contains(err.Error(), "output rejected") {
		t.Fatalf("distributed stop with failed state output = %v", err)
	}
}
