package remote

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/hubop"
	"github.com/ShizukaJiku/gitsi/internal/layout"
	"github.com/ShizukaJiku/gitsi/internal/module"
	"github.com/ShizukaJiku/gitsi/internal/transport"
)

type getResultCaller struct {
	response []byte
	err      error
}

func (*getResultCaller) RemoteOS() string { return "linux" }
func (*getResultCaller) Run(context.Context, string) (transport.Result, error) {
	return transport.Result{}, errors.New("unexpected Run")
}
func (*getResultCaller) Stream(context.Context, string) (transport.Stream, error) {
	return nil, errors.New("unexpected Stream")
}
func (*getResultCaller) Forward(context.Context, []transport.Forward) (transport.Tunnel, error) {
	return nil, errors.New("unexpected Forward")
}
func (c *getResultCaller) Call(_ context.Context, _ string, stdin io.Reader, stdout, _ io.Writer) (int, error) {
	_, _ = io.Copy(io.Discard, stdin)
	if c.err != nil {
		return 1, c.err
	}
	_, err := stdout.Write(c.response)
	return 0, err
}

func resultEnv(t *testing.T, caller *getResultCaller) (*module.Env, *bytes.Buffer) {
	t.Helper()
	cfg := config.Default()
	cfg.Role = config.RoleEdge
	var stdout bytes.Buffer
	env := &module.Env{
		Config: cfg, Transport: caller, Stdout: &stdout,
		HubOps:   map[string]module.HubOp{"run.get": {Name: "run.get"}},
		LayoutFn: func(context.Context) (layout.Layout, error) { return layout.Layout{Binary: "/opt/gitsi"}, nil },
	}
	return env, &stdout
}

func resultEnvelope(t *testing.T, result any) []byte {
	t.Helper()
	payload, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	line, err := hubop.Marshal(hubop.Response{V: hubop.Version, OK: true, Result: payload})
	if err != nil {
		t.Fatal(err)
	}
	return append(line, '\n')
}

func TestGetResultHandlesNoPathAndHubError(t *testing.T) {
	caller := &getResultCaller{response: resultEnvelope(t, leftItem{NoPath: true})}
	env, _ := resultEnv(t, caller)
	err := getResult(t.Context(), env, getArgs{Repo: "repo", Path: "TestResults"}, "repo-work", func(context.Context, *module.Env, string, string) (string, error) {
		t.Fatal("take must not run when the hub found no path")
		return "", nil
	})
	if err == nil || !strings.Contains(err.Error(), "there is no TestResults in the hub's working folder (repo-work)") {
		t.Fatalf("missing result path = %v", err)
	}

	cause := errors.New("hub unavailable")
	caller.err = cause
	if err := getResult(t.Context(), env, getArgs{Repo: "repo", Path: "TestResults"}, "repo-work", func(context.Context, *module.Env, string, string) (string, error) {
		t.Fatal("take must not run when the hub call fails")
		return "", nil
	}); !errors.Is(err, cause) {
		t.Fatalf("hub call error = %v", err)
	}
}

func TestGetResultReturnsTakeErrorsAndPrintsSuccessfulDestination(t *testing.T) {
	caller := &getResultCaller{response: resultEnvelope(t, leftItem{ID: "0123456789abcdef"})}
	env, stdout := resultEnv(t, caller)
	cause := errors.New("download failed")
	if err := getResult(t.Context(), env, getArgs{Job: "deadbeef", Path: "TestResults"}, "job-work", func(_ context.Context, _ *module.Env, id, dir string) (string, error) {
		if id != "0123456789abcdef" || dir == "" {
			t.Fatalf("take args = %q, %q", id, dir)
		}
		return "", cause
	}); !errors.Is(err, cause) {
		t.Fatalf("take error = %v", err)
	}

	got := "C:/Users/user/Downloads/gitsi/TestResults"
	if err := getResult(t.Context(), env, getArgs{Job: "deadbeef", Path: "TestResults"}, "job-work", func(context.Context, *module.Env, string, string) (string, error) {
		return got, nil
	}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stdout.String(), "Received: "+got) {
		t.Fatalf("stdout = %q", stdout.String())
	}
}

var _ transport.Caller = (*getResultCaller)(nil)
