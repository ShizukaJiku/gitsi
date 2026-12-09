package devstackcmd

import (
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
	"github.com/ShizukaJiku/gitsi/internal/policy"
	"github.com/ShizukaJiku/gitsi/internal/transport"
)

// clientHub answers docker.client-hashes like a hub that publishes no docker client, and records what it was asked.
type clientHub struct{ ops []string }

func (*clientHub) Run(context.Context, string) (transport.Result, error) {
	return transport.Result{}, nil
}
func (*clientHub) Stream(context.Context, string) (transport.Stream, error) { return nil, nil }
func (*clientHub) Forward(context.Context, []transport.Forward) (transport.Tunnel, error) {
	return nil, nil
}

func (h *clientHub) Call(_ context.Context, _ string, stdin io.Reader, stdout, _ io.Writer) (int, error) {
	var req hubop.Request
	if err := json.NewDecoder(stdin).Decode(&req); err != nil {
		return 0, err
	}
	h.ops = append(h.ops, req.Op)
	_, err := io.WriteString(stdout, `{"v":1,"ok":true,"result":{"docker.exe":{"found":false}}}`)
	return 0, err
}

func (*clientHub) Fetch(context.Context, string, string) error {
	return errors.New("nothing to download")
}

// devstack asks the hub's gitsi for the docker client's hashes through the operation the docker module declares (by name, no
// import), and needs exec before asking.
func TestPrepareDockerAsksTheHubOperation(t *testing.T) {
	for _, v := range []string{"USERPROFILE", "HOME", "LOCALAPPDATA"} {
		t.Setenv(v, t.TempDir())
	}
	hub := &clientHub{}
	cfg := config.Default()
	cfg.Policy.AllowExec = true
	env := &module.Env{Quiet: true, Config: cfg, Transport: hub,
		HubOps: module.IndexHubOps([]module.HubOp{{Name: "docker.client-hashes", Feature: policy.Exec}}),
		LayoutFn: func(context.Context) (layout.Layout, error) {
			return layout.Layout{Home: "C:/hub", Binary: "C:/hub/gitsi.exe"}, nil
		},
	}
	if _, _, err := prepareDocker(t.Context(), env); err == nil || !strings.Contains(err.Error(), "does not publish the docker client") {
		t.Fatalf("%v", err)
	}
	if strings.Join(hub.ops, ",") != "docker.client-hashes" {
		t.Fatalf("%v", hub.ops)
	}

	cfg.Policy.AllowExec = false
	hub.ops = nil
	if _, _, err := prepareDocker(t.Context(), env); err == nil || len(hub.ops) != 0 {
		t.Fatalf("without exec it does not ask the hub: %v %v", err, hub.ops)
	}
}
