package devstackcmd

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/devstack"
	"github.com/ShizukaJiku/gitsi/internal/gateway"
	"github.com/ShizukaJiku/gitsi/internal/version"
)

func TestOldGatewayWarnsOnlyOfAContainerOnAnotherVersion(t *testing.T) {
	same, _ := json.Marshal(map[string]string{"version": version.Version})
	container := &devstack.Routing{Gateway: "shop-gateway"}
	for _, c := range []struct {
		routing *devstack.Routing
		status  string
		want    string
	}{
		{container, string(same), ""},
		{container, `{"version":"4.2.0"}`, "shop-gateway runs gitsi 4.2.0"},
		{container, `{"role":"hub"}`, "older than 5.1.0"},
		{&devstack.Routing{}, `{"version":"4.2.0"}`, ""},                           // the hub's own: up replaces it
		{&devstack.Routing{Address: "gitsi"}, `{"version":"4.2.0"}`, "restart it"}, // the user's: up leaves it running
		{nil, `{}`, ""},
	} {
		got := oldGateway(c.routing, json.RawMessage(c.status))
		if (got == "") != (c.want == "") || !strings.Contains(got, c.want) {
			t.Errorf("%+v %s = %q, want %q", c.routing, c.status, got, c.want)
		}
	}
}

// What holds the port of the hub's own gateway is named, and nothing is started or stopped.
func TestTheHubsGatewaySaysWhoHoldsItsPort(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			conn.Close()
		}
	}()
	t.Setenv("GITSI_GATEWAY_DIR", t.TempDir())
	t.Setenv("GITSI_GATEWAY_CONTROL", listener.Addr().String())
	for holder, want := range map[string]string{"shop-gateway\n": "docker stop shop-gateway", "": "another program holds"} {
		e := devstack.Engine{Manifest: devstack.Manifest{Routing: &devstack.Routing{}},
			Run: func(context.Context, string, map[string]string, io.Reader, ...string) ([]byte, error) {
				return []byte(holder), nil
			}}
		if _, err := hubGateway(t.Context(), e, gateway.Command{Verb: "up"}); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v", holder, err)
		}
	}
}
