package devstackcmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/devstack"
	"github.com/ShizukaJiku/gitsi/internal/hubop"
	"github.com/ShizukaJiku/gitsi/internal/module"
)

func TestUnansweredDevelopReportsOnlyActionableUncertainty(t *testing.T) {
	t.Run("no selected project", func(t *testing.T) {
		env, original := droppedDevelopError(t, nil)
		err := unansweredDevelop(t.Context(), env, "debug", debugResult{}, original)
		if !hubop.Unanswered(err) {
			t.Fatalf("unanswered call without project = %v", err)
		}
	})

	t.Run("canceled before the status query", func(t *testing.T) {
		env, original := droppedDevelopError(t, nil)
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		err := unansweredDevelop(ctx, env, "undo", debugResult{Project: "shop"}, original)
		if err == nil || !strings.Contains(err.Error(), "stopped before the hub answered") {
			t.Fatalf("canceled unanswered call = %v", err)
		}
	})

	t.Run("status query also fails", func(t *testing.T) {
		statusErr := errors.New("status transport failed")
		env, original := droppedDevelopError(t, map[string]hubop.Handler{
			"devstack.status": func(context.Context, json.RawMessage, func(hubop.Event)) (any, error) { return nil, statusErr },
		})
		err := unansweredDevelop(t.Context(), env, "follow", debugResult{Project: "shop", Environment: "dev"}, original)
		if !hubop.Unanswered(err) || !strings.Contains(err.Error(), statusErr.Error()) {
			t.Fatalf("status failure was not reported with the original uncertainty: %v", err)
		}
	})

	t.Run("status is displayed without retrying", func(t *testing.T) {
		env, original := droppedDevelopError(t, map[string]hubop.Handler{
			"devstack.status": func(context.Context, json.RawMessage, func(hubop.Event)) (any, error) {
				return devstack.State{Stage: "building", Failure: "not yet known"}, nil
			},
		})
		err := unansweredDevelop(t.Context(), env, "debug", debugResult{Project: "shop", Environment: "dev"}, original)
		if err == nil || !strings.Contains(err.Error(), "nothing was run again") || !strings.Contains(env.Stdout.(*bytes.Buffer).String(), "building") {
			t.Fatalf("uncertain action state = %v, stdout %q", err, env.Stdout.(*bytes.Buffer).String())
		}
	})
}

func droppedDevelopError(t *testing.T, ops map[string]hubop.Handler) (*module.Env, error) {
	t.Helper()
	if ops == nil {
		ops = map[string]hubop.Handler{}
	}
	ops["devstack.develop"] = func(context.Context, json.RawMessage, func(hubop.Event)) (any, error) {
		return nil, errDropped
	}
	env, _, _ := edgeEnv(&hubFake{ops: ops})
	env.Quiet = true
	err := remote(t.Context(), env, request{Verb: "develop", Project: "shop", Environment: "dev"}, nil)
	if !hubop.Unanswered(err) {
		t.Fatalf("fake develop call returned %v, want an unanswered operation", err)
	}
	return env, err
}

func TestSuperviseReturnsOnContextOrGatewayTermination(t *testing.T) {
	var stderr bytes.Buffer
	env := &module.Env{Stderr: &stderr}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := supervise(ctx, env, request{Project: "shop", Environment: "dev"}, edgeGateway{}); err != nil {
		t.Fatalf("supervise canceled context = %v", err)
	}
	stopped := make(chan error, 1)
	stopped <- nil
	if err := supervise(t.Context(), env, request{Project: "shop", Environment: "dev"}, edgeGateway{watch: stopped}); err != nil || !strings.Contains(stderr.String(), "The stack keeps running") {
		t.Fatalf("supervise stopped from another terminal = %v, %q", err, stderr.String())
	}
	want := errors.New("gateway session ended")
	watch := make(chan error, 1)
	watch <- want
	if err := supervise(t.Context(), env, request{Project: "shop", Environment: "dev"}, edgeGateway{watch: watch}); !errors.Is(err, want) {
		t.Fatalf("supervise gateway termination = %v", err)
	}
}

func TestPatchBaseRejectsUnrelatedRepositoryHistory(t *testing.T) {
	dir, _, git := edgeRepo(t)
	other := t.TempDir()
	otherGit := func(args ...string) string {
		t.Helper()
		out, err := devstack.Exec(t.Context(), other, nil, nil, append([]string{"git", "-c", "user.name=Other", "-c", "user.email=other@example.invalid"}, args...)...)
		if err != nil {
			t.Fatalf("git %v: %v", args, err)
		}
		return strings.TrimSpace(string(out))
	}
	otherGit("init", "--quiet", "-b", "isolated")
	if err := os.WriteFile(filepath.Join(other, "isolated.txt"), []byte("separate history\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	otherGit("add", ".")
	otherGit("commit", "-qm", "isolated root")
	commit := otherGit("rev-parse", "HEAD")
	git("fetch", other, commit)
	if _, err := patchBase(t.Context(), dir, debugResult{Branch: "development", Mirror: commit}, nil); err == nil || !strings.Contains(err.Error(), "shares no history") {
		t.Fatalf("patchBase with unrelated history = %v", err)
	}
}
