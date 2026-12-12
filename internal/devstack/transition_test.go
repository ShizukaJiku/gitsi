package devstack

import (
	"context"
	"fmt"
	"io"
	"slices"
	"testing"
)

// begin retains each deployed image so a rollback can restore it. When that image was already pruned, there is nothing to keep
// and rollback could not restore it either, so the deployment that replaces it must not be blocked.
func TestBeginSkipsRetainWhenTheDeployedImageIsGone(t *testing.T) {
	run := func(_ context.Context, _ string, _ map[string]string, _ io.Reader, args ...string) ([]byte, error) {
		switch {
		case slices.Contains(args, "ps"):
			return []byte("cid123\n"), nil
		case slices.Contains(args, "inspect"):
			// {{service}} {{.Config.Image}} {{.Image}} {{.Id}}
			return []byte("svc img:tag sha256:DEADBEEF cid123\n"), nil
		case slices.Contains(args, "tag"):
			return nil, fmt.Errorf("docker: command failed (exit status 1): Error response from daemon: No such image: sha256:DEADBEEF")
		}
		return nil, nil
	}
	e := Engine{Work: t.TempDir(), Manifest: Manifest{Project: "proj"}, Run: run}
	s := &State{
		Applied:   &Plan{Project: "proj", Components: []Planned{{Name: "svc", Compose: "g/svc", Kind: "service"}}},
		effective: "eff", // non-empty: skip saving the effective configuration
	}
	if err := e.begin(context.Background(), e, s); err != nil {
		t.Fatalf("a pruned deployed image must not block the deployment, got: %v", err)
	}
	if got := s.change.Images["proj-g/svc"].Retained; got != "" {
		t.Fatalf("the retained tag was never created, so it must be cleared from the state, got %q", got)
	}

	// Any other docker failure must still stop here.
	run2 := func(ctx context.Context, dir string, env map[string]string, in io.Reader, args ...string) ([]byte, error) {
		if slices.Contains(args, "tag") {
			return nil, fmt.Errorf("docker: command failed (exit status 1): Cannot connect to the Docker daemon")
		}
		return run(ctx, dir, env, in, args...)
	}
	e2 := Engine{Work: t.TempDir(), Manifest: Manifest{Project: "proj"}, Run: run2}
	s2 := &State{Applied: s.Applied, effective: "eff"}
	if err := e2.begin(context.Background(), e2, s2); err == nil {
		t.Fatal("a docker failure other than a missing image must still stop begin")
	}
}
