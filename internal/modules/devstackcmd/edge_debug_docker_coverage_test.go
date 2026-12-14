package devstackcmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/devstack"
	"github.com/ShizukaJiku/gitsi/internal/hubop"
	"github.com/ShizukaJiku/gitsi/internal/layout"
	"github.com/ShizukaJiku/gitsi/internal/module"
	"github.com/ShizukaJiku/gitsi/internal/policy"
	"github.com/ShizukaJiku/gitsi/internal/transport"
)

func TestEdgeDevelopPropagatesResolutionAndApplyFailures(t *testing.T) {
	t.Run("resolution", func(t *testing.T) {
		want := errors.New("hub unavailable")
		h := &hubFake{ops: map[string]hubop.Handler{"devstack.develop": func(context.Context, json.RawMessage, func(hubop.Event)) (any, error) {
			return nil, want
		}}}
		env, _, _ := edgeEnv(h)
		env.Quiet = true
		if err := edgeDevelop(t.Context(), env, "undo", developOptions{project: "shop", service: "api"}); err == nil || !strings.Contains(err.Error(), want.Error()) {
			t.Fatalf("resolution error = %v", err)
		}
	})

	t.Run("apply", func(t *testing.T) {
		want := errors.New("deployment rejected")
		calls := 0
		h := &hubFake{ops: map[string]hubop.Handler{"devstack.develop": func(_ context.Context, _ json.RawMessage, emit func(hubop.Event)) (any, error) {
			calls++
			if calls == 1 {
				return debugResult{Project: "shop", Service: "api", Environment: "local", Commit: "abc"}, nil
			}
			emit(hubop.Event{Type: "progress", Message: "building"})
			return nil, want
		}}}
		env, _, _ := edgeEnv(h)
		env.Quiet = true
		if err := edgeDevelop(t.Context(), env, "undo", developOptions{project: "shop", service: "api"}); err == nil || !strings.Contains(err.Error(), want.Error()) {
			t.Fatalf("apply error = %v", err)
		}
		if calls != 2 {
			t.Fatalf("hub calls = %d, want resolution and apply", calls)
		}
	})
}

func TestSendPatchReturnsTransportFailure(t *testing.T) {
	env, _, _ := edgeEnv(&hubFake{})
	if _, err := sendPatch(t.Context(), env, []byte("patch"), "shop"); err == nil || !strings.Contains(err.Error(), "not used") {
		t.Fatalf("sendPatch without a mailbox transport = %v", err)
	}
}

type edgeForwardFailure struct{ *hubFake }

func (edgeForwardFailure) Forward(context.Context, []transport.Forward) (transport.Tunnel, error) {
	return nil, errors.New("forwarding refused")
}

func TestEdgeDebugReportsTunnelOpenFailure(t *testing.T) {
	dir, _, git := edgeRepo(t)
	t.Chdir(dir)
	head := git("rev-parse", "HEAD")
	h := &hubFake{ops: map[string]hubop.Handler{"devstack.develop": func(_ context.Context, raw json.RawMessage, _ func(hubop.Event)) (any, error) {
		var req debugArgs
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		if req.Resolve {
			return debugResult{Project: "shop", Service: "api", Environment: "local", Branch: "development", Mirror: head}, nil
		}
		return debugResult{Project: "shop", Service: "api", Environment: "local", Port: 5005}, nil
	}}}
	env, _, _ := edgeEnv(h)
	env.Quiet = true
	env.Config.Policy.Audit = false
	env.Transport = edgeForwardFailure{hubFake: h}
	err := edgeDevelop(t.Context(), env, "debug", developOptions{project: "shop", service: "api"})
	if err == nil || !strings.Contains(err.Error(), "could not open the tunnel to the debugger") || !strings.Contains(err.Error(), "forwarding refused") {
		t.Fatalf("tunnel open error = %v", err)
	}
}

func TestEdgeDevelopRequiresRepositoryWhenSelectionIsIncomplete(t *testing.T) {
	t.Chdir(t.TempDir())
	h := &hubFake{}
	env, _, _ := edgeEnv(h)
	env.Quiet = true
	err := edgeDevelop(t.Context(), env, "undo", developOptions{project: "shop"})
	if err == nil || !strings.Contains(err.Error(), "run from the service repository") {
		t.Fatalf("incomplete selection outside a repository = %v", err)
	}
	if len(h.calls) != 0 {
		t.Fatalf("must reject before contacting hub: %v", h.calls)
	}
}

func TestEdgeDevelopRejectsOversizedPatchBeforeUpload(t *testing.T) {
	dir, base, _ := edgeRepo(t)
	t.Chdir(dir)
	// One long line avoids adding newline overhead to the patch-size boundary.
	if err := os.WriteFile(filepath.Join(dir, "large.bin"), bytesOf('x', devstack.MaxPatch+1), 0o600); err != nil {
		t.Fatal(err)
	}
	calls := 0
	h := &hubFake{ops: map[string]hubop.Handler{"devstack.develop": func(_ context.Context, _ json.RawMessage, _ func(hubop.Event)) (any, error) {
		calls++
		return debugResult{Project: "shop", Service: "api", Environment: "local", Branch: "main", Mirror: base}, nil
	}}}
	env, _, _ := edgeEnv(h)
	env.Quiet = true
	err := edgeDevelop(t.Context(), env, "debug", developOptions{project: "shop", service: "api"})
	if err == nil || !strings.Contains(err.Error(), "the changes are") || !strings.Contains(err.Error(), "commit or ignore generated files") {
		t.Fatalf("oversized patch = %v", err)
	}
	if calls != 1 {
		t.Fatalf("oversized patch must be rejected before apply/upload, hub calls = %d", calls)
	}
}

func bytesOf(b byte, n int) []byte { return bytes.Repeat([]byte{b}, n) }

// A transport that advertises a client but fails to fetch it reaches the verified-install boundary in prepareDocker.
type dockerFetchFailure struct{ *clientHub }

func (dockerFetchFailure) Fetch(context.Context, string, string) error {
	return errors.New("fetch interrupted")
}

func (dockerFetchFailure) Call(_ context.Context, _ string, _ io.Reader, stdout, _ io.Writer) (int, error) {
	_, err := io.WriteString(stdout, `{"v":1,"ok":true,"result":{"docker.exe":{"sha256":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","size":1,"found":true}}}`)
	return 0, err
}

func TestPrepareDockerReportsFailedVerifiedDownload(t *testing.T) {
	for _, key := range []string{"USERPROFILE", "HOME", "LOCALAPPDATA"} {
		t.Setenv(key, t.TempDir())
	}
	cfg := config.Default()
	cfg.Policy.AllowExec = true
	env := &module.Env{
		Config: cfg, Transport: dockerFetchFailure{clientHub: &clientHub{}},
		HubOps: module.IndexHubOps([]module.HubOp{{Name: "docker.client-hashes", Feature: policy.Exec}}),
		LayoutFn: func(context.Context) (layout.Layout, error) {
			return layout.Layout{Home: "C:/hub", Binary: "C:/hub/gitsi.exe"}, nil
		},
	}
	_, _, err := prepareDocker(t.Context(), env)
	if err == nil || !strings.Contains(err.Error(), "install the verified Docker client from the hub") || !strings.Contains(err.Error(), "fetch interrupted") {
		t.Fatalf("download failure = %v", err)
	}
}

var _ transport.Fetcher = dockerFetchFailure{}
