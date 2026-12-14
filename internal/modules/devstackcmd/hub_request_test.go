package devstackcmd

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/devstack"
	"github.com/ShizukaJiku/gitsi/internal/hubop"
	"github.com/ShizukaJiku/gitsi/internal/module"
)

func TestHubRunRejectsInvalidRequestsBeforeUsingTheSession(t *testing.T) {
	t.Setenv("DOCKER_CONFIG", t.TempDir())
	cfg := config.Default()
	cfg.Role = config.RoleHub
	env := &module.Env{Config: cfg}
	valid, err := json.Marshal(request{Project: "shop", Environment: "dev"})
	if err != nil {
		t.Fatal(err)
	}
	tooLarge := []byte(strings.Repeat(" ", 128<<10+1))
	for _, tc := range []struct {
		name string
		verb string
		raw  []byte
	}{
		{name: "malformed JSON", verb: "status", raw: []byte("{")},
		{name: "oversized request", verb: "status", raw: tooLarge},
		{name: "invalid project", verb: "status", raw: []byte(`{"project":"../shop","environment":"dev"}`)},
		{name: "invalid environment", verb: "status", raw: []byte(`{"project":"shop","environment":"../dev"}`)},
		{name: "invalid proxy", verb: "status", raw: []byte(`{"project":"shop","environment":"dev","proxy":"file:///tmp"}`)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := hubRun(t.Context(), env, tc.verb, tc.raw, func(hubop.Event) {})
			if err == nil {
				t.Fatal("invalid request was accepted")
			}
		})
	}
	got, err := hubRun(t.Context(), env, "status", valid, func(hubop.Event) {})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := got.(devstack.State); !ok {
		t.Fatalf("status returned %T, want devstack.State", got)
	}
}
