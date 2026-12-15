package devstackcmd

import (
	"context"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/devstack"
	"github.com/ShizukaJiku/gitsi/internal/hubop"
)

func TestDistributedReadAndStopOperations(t *testing.T) {
	t.Setenv("GITSI_GATEWAY_DIR", t.TempDir())
	for _, verb := range []string{"status", "stop", "routes", "plan"} {
		t.Run(verb, func(t *testing.T) {
			value := any(devstack.State{Stage: "idle"})
			if verb == "routes" {
				value = routesReply{Rows: []devstack.RouteRow{{Destination: "db", Consumer: "api", Name: "db", Resolves: "10.0.0.2"}}}
			}
			if verb == "plan" {
				value = devstack.Plan{Project: "shop", Environment: "local"}
			}
			h := &hubFake{ops: map[string]hubop.Handler{"devstack." + verb: answer(value)}}
			env, stdout, _ := edgeEnv(h)
			env.Quiet = true
			runVerb := verb
			revision := ""
			if runVerb == "plan" {
				revision = "0123456789abcdef"
			}
			if err := (mod{}).distributed(context.Background(), env, runVerb, "", revision,
				devstack.Engine{Env: "local", Manifest: devstack.Manifest{Project: "shop"}}, nil, false, fixMode{}, false, false); err != nil {
				t.Fatal(err)
			}
			if len(h.calls) != 1 || h.calls[0] != "devstack."+verb {
				t.Fatalf("hub calls = %v", h.calls)
			}
			if verb == "routes" && !strings.Contains(stdout.String(), "api") {
				t.Fatalf("route output = %q", stdout.String())
			}
		})
	}
}
