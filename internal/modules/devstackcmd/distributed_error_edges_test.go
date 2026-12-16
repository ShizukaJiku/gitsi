package devstackcmd

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/devstack"
	"github.com/ShizukaJiku/gitsi/internal/hubop"
)

func TestRemoteUpRendersAllStageEventTypes(t *testing.T) {
	h := &hubFake{ops: map[string]hubop.Handler{
		"devstack.up": func(_ context.Context, _ json.RawMessage, emit func(hubop.Event)) (any, error) {
			emit(hubop.Event{Type: "stage", Message: "build"})
			emit(hubop.Event{Type: "stage-fail", Message: "build"})
			emit(hubop.Event{Type: "progress", Message: "image pull"})
			return devstack.State{Stage: "build"}, nil
		},
	}}
	env, _, _ := edgeEnv(h)
	if err := remote(t.Context(), env, request{Verb: "up", Project: "shop", Environment: "dev"}, &devstack.State{}); err != nil {
		t.Fatal(err)
	}
}

func TestUnansweredUpReportsFailedFollowUpAndKnownIdleState(t *testing.T) {
	t.Run("status query fails", func(t *testing.T) {
		statusErr := errors.New("status connection failed")
		h := &hubFake{ops: map[string]hubop.Handler{
			"devstack.up":     func(context.Context, json.RawMessage, func(hubop.Event)) (any, error) { return nil, errDropped },
			"devstack.status": func(context.Context, json.RawMessage, func(hubop.Event)) (any, error) { return nil, statusErr },
		}}
		env, _, _ := edgeEnv(h)
		original := remote(t.Context(), env, request{Verb: "up", Project: "shop", Environment: "dev"}, nil)
		err := unansweredUp(t.Context(), env, request{Verb: "up", Project: "shop", Environment: "dev"}, original, false)
		if err == nil || !strings.Contains(err.Error(), statusErr.Error()) || !hubop.Unanswered(err) {
			t.Fatalf("status failure result = %v", err)
		}
	})

	t.Run("status shows no interrupted change", func(t *testing.T) {
		h := &hubFake{ops: map[string]hubop.Handler{
			"devstack.up":     func(context.Context, json.RawMessage, func(hubop.Event)) (any, error) { return nil, errDropped },
			"devstack.status": answer(devstack.State{Stage: "idle"}),
		}}
		env, stdout, _ := edgeEnv(h)
		original := remote(t.Context(), env, request{Verb: "up", Project: "shop", Environment: "dev"}, nil)
		err := unansweredUp(t.Context(), env, request{Verb: "up", Project: "shop", Environment: "dev"}, original, false)
		if err == nil || !strings.Contains(err.Error(), "current one") || !strings.Contains(stdout.String(), "Stage: idle") {
			t.Fatalf("idle status result = %v, stdout %q", err, stdout.String())
		}
	})

	t.Run("state output failure", func(t *testing.T) {
		h := &hubFake{ops: map[string]hubop.Handler{
			"devstack.up":     func(context.Context, json.RawMessage, func(hubop.Event)) (any, error) { return nil, errDropped },
			"devstack.status": answer(devstack.State{Stage: "idle"}),
		}}
		env, _, _ := edgeEnv(h)
		env.Stdout = rejectedWriter{}
		original := remote(t.Context(), env, request{Verb: "up", Project: "shop", Environment: "dev"}, nil)
		err := unansweredUp(t.Context(), env, request{Verb: "up", Project: "shop", Environment: "dev"}, original, true)
		if err == nil || !strings.Contains(err.Error(), "output rejected") {
			t.Fatalf("state output error = %v", err)
		}
	})
}

func TestSendBundleReturnsWhenHubCannotOpenDropSession(t *testing.T) {
	source := filepath.Join(t.TempDir(), "devstack.yml")
	const manifestText = `{"x-devstack":{"version":1,"project":"shop","mode":"hub","environments":{"dev":{}},"components":{"api":{"kind":"virtual"}},"selections":{"default":["api"]}}}`
	if err := os.WriteFile(source, []byte(manifestText), 0o600); err != nil {
		t.Fatal(err)
	}
	manifest, err := devstack.Read(t.Context(), nil, source)
	if err != nil {
		t.Fatal(err)
	}
	env, _, _ := edgeEnv(&hubFake{})
	if _, err := sendBundle(t.Context(), env, source, manifest, false); err == nil || !strings.Contains(err.Error(), "hub did not answer the greeting") {
		t.Fatalf("bundle upload without a drop-capable session = %v", err)
	}
}

func TestDistributedPlanStopsWhenProjectBundleCannotBeBuilt(t *testing.T) {
	h := &hubFake{}
	env, _, _ := edgeEnv(h)
	err := (mod{}).distributed(t.Context(), env, "plan", filepath.Join(t.TempDir(), "missing-devstack.yml"), "",
		devstack.Engine{Env: "dev", Manifest: devstack.Manifest{Project: "shop"}}, nil, false, fixMode{}, updateMode{}, false, false, false)
	if err == nil || len(h.calls) != 0 {
		t.Fatalf("plan with an unreadable source = %v, hub calls %v", err, h.calls)
	}
}

type rejectedWriter struct{}

func (rejectedWriter) Write([]byte) (int, error) { return 0, errors.New("output rejected") }

var _ io.Writer = rejectedWriter{}
