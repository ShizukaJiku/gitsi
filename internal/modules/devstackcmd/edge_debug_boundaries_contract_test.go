package devstackcmd

import (
	"context"
	"encoding/json"
	"io"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/hubop"
)

func TestEdgeDevelopDebugRejectsMissingMirrorCommit(t *testing.T) {
	dir, _, _ := edgeRepo(t)
	t.Chdir(dir)
	hub := &hubFake{ops: map[string]hubop.Handler{
		"devstack.develop": func(_ context.Context, raw json.RawMessage, _ func(hubop.Event)) (any, error) {
			var req debugArgs
			if err := json.Unmarshal(raw, &req); err != nil {
				return nil, err
			}
			return debugResult{Project: "shop", Service: "api", Branch: "main", Mirror: strings.Repeat("a", 40)}, nil
		},
	}}
	env, _, _ := edgeEnv(hub)
	env.Quiet = true
	err := edgeDevelop(t.Context(), env, "debug", developOptions{project: "shop", service: "api"})
	if err == nil || !strings.Contains(err.Error(), "fetch origin and rebase onto origin/main") {
		t.Fatalf("missing mirror commit: %v", err)
	}
	if len(hub.calls) != 2 { // which service, and where the histories meet: nothing is deployed
		t.Fatalf("hub should only resolve the target before rejecting the mirror: %v", hub.calls)
	}
}

func TestWorkingPatchReportsInvalidDiffBase(t *testing.T) {
	dir, _, _ := edgeRepo(t)
	if patch, files, err := workingPatch(t.Context(), dir, "not-a-commit", io.Discard); err == nil || patch != nil || files != 0 || !strings.Contains(err.Error(), "compute the changes") {
		t.Fatalf("invalid base result = %q, %d, %v", patch, files, err)
	}
}

func TestEdgeDevelopJSONReturnsHubResult(t *testing.T) {
	t.Chdir(t.TempDir())
	hub := &hubFake{ops: map[string]hubop.Handler{
		"devstack.develop": func(_ context.Context, raw json.RawMessage, _ func(hubop.Event)) (any, error) {
			var req debugArgs
			if err := json.Unmarshal(raw, &req); err != nil {
				return nil, err
			}
			return debugResult{Project: req.Project, Service: req.Service, Environment: "dev", Commit: "abcdef012345"}, nil
		},
	}}
	env, stdout, _ := edgeEnv(hub)
	env.Quiet, env.JSON = true, true
	if err := edgeDevelop(t.Context(), env, "undo", developOptions{project: "shop", service: "api"}); err != nil {
		t.Fatal(err)
	}
	if got := stdout.String(); !strings.Contains(got, `"project": "shop"`) || !strings.Contains(got, `"commit": "abcdef012345"`) {
		t.Fatalf("JSON result = %q", got)
	}
}
