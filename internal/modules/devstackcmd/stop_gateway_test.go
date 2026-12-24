package devstackcmd

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/gateway"
)

// From another terminal: status names the process that keeps the destinations open, and connect -stop ends only that.
func TestAnotherTerminalSeesAndStopsTheEdgeGateway(t *testing.T) {
	t.Setenv("GITSI_GATEWAY_DIR", t.TempDir())
	key := filepath.Join(t.TempDir(), "id")
	if err := os.WriteFile(key+".pub", []byte("ssh-ed25519 "+t.Name()+" me"), 0o600); err != nil {
		t.Fatal(err)
	}
	env, out, _ := edgeEnv(&hubFake{})
	env.Config.Hub.KeyFile = key
	r := request{Project: "shop", Environment: "dev"}

	printEdgeGateway(t.Context(), env, r)
	if err := stopEdgeGateway(t.Context(), env, "shop"); err != nil || !strings.HasPrefix(out.String(), "No terminal of this machine") {
		t.Fatalf("%v %s", err, out)
	}

	opts, _, err := edgeGatewayOptions(env, "shop")
	if err != nil {
		t.Fatal(err)
	}
	opts.Edge = false // the edge's side would dial a hub; its control is the same
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	ended := make(chan error, 1)
	go func() { ended <- gateway.Run(ctx, opts, nil) }()
	if err := waitGateway(ctx, ended, func(ctx context.Context) error {
		_, err := gateway.Call(ctx, opts, gateway.Command{Verb: "status"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	printEdgeGateway(ctx, env, r)
	if !strings.Contains(out.String(), "PID "+strconv.Itoa(os.Getpid())) || !strings.Contains(out.String(), "connect --project shop --env dev -stop") {
		t.Fatalf("%s", out)
	}
	if err := stopEdgeGateway(ctx, env, "shop"); err != nil {
		t.Fatal(err)
	}
	if err := <-ended; err != nil {
		t.Fatalf("the command that kept them open must end well: %v", err)
	}
}
